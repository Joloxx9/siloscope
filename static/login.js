"use strict";

// Sign-in page: the password step, then the two-step code step when Silo
// asks for one. On success, return to the page the visitor was trying to open.
(() => {
  const $ = id => document.getElementById(id);
  const loginForm = $("login-form");
  const secondForm = $("second-form");
  let challenge = "";
  let methods = [];
  let useRecovery = false;

  function destination() {
    const next = new URLSearchParams(location.search).get("next") || "/";
    // Only same-site paths: never an absolute or protocol-relative URL.
    return next.startsWith("/") && !next.startsWith("//") && !next.startsWith("/\\") ? next : "/";
  }

  function showError(element, message) {
    element.textContent = message;
    element.hidden = !message;
  }

  async function post(path, body) {
    const response = await fetch(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body), credentials: "same-origin" });
    let payload = {};
    try { payload = await response.json(); } catch {}
    if (!response.ok) throw new Error(payload.error || "Logowanie nie powiodło się. Spróbuj ponownie.");
    return payload;
  }

  function busy(button, on, label) {
    button.disabled = on;
    button.textContent = on ? "Logowanie…" : label;
  }

  function showSecondStep() {
    loginForm.hidden = true;
    secondForm.hidden = false;
    useRecovery = !methods.includes("totp") && methods.includes("recovery");
    updateSecondStep();
  }

  function updateSecondStep() {
    $("second-label").textContent = useRecovery ? "Kod odzyskiwania" : "Kod z aplikacji uwierzytelniającej";
    $("second-hint").textContent = useRecovery
      ? "Wpisz jeden z kodów odzyskiwania zapisanych przy włączaniu logowania dwuetapowego."
      : "Wpisz sześciocyfrowy kod z aplikacji uwierzytelniającej.";
    const input = $("second-code");
    input.value = "";
    input.inputMode = useRecovery ? "text" : "numeric";
    input.autocomplete = useRecovery ? "off" : "one-time-code";
    const switcher = $("second-switch");
    switcher.hidden = !(methods.includes("totp") && methods.includes("recovery"));
    switcher.textContent = useRecovery ? "Użyj aplikacji uwierzytelniającej" : "Użyj kodu odzyskiwania";
    showError($("second-error"), "");
    input.focus();
  }

  // A refused one-click sign-in from Silo lands here with a reason.
  const launchMessages = {
    secret: "Link z Silo używa innego sekretu niż Siloscope. Zaloguj się poniżej, a potem skopiuj sekret z Ustawienia → Otwieranie z Silo do pola Launch secret pluginu w Silo.",
    expired: "Ten link z Silo wygasł albo został już użyty. Otwórz Siloscope ponownie z menu Silo albo zaloguj się poniżej.",
    admin: "Według Silo to konto nie jest aktywnym administratorem.",
    silo: "Siloscope nie mógł sprawdzić twojego konta w Silo. Spróbuj za chwilę albo zaloguj się poniżej.",
    invalid: "Ten link z Silo był nieprawidłowy. Otwórz Siloscope ponownie z menu Silo albo zaloguj się poniżej.",
  };
  const params = new URLSearchParams(location.search);
  const launchReason = params.get("launch");
  if (launchReason) {
    showError($("login-error"), launchMessages[launchReason] || launchMessages.invalid);
    params.delete("launch");
    const query = params.toString();
    history.replaceState(null, "", location.pathname + (query ? `?${query}` : ""));
  }

  $("login-reveal").addEventListener("click", event => {
    const input = $("login-password");
    const reveal = input.type === "password";
    input.type = reveal ? "text" : "password";
    event.currentTarget.textContent = reveal ? "Ukryj" : "Pokaż";
    event.currentTarget.setAttribute("aria-pressed", String(reveal));
    event.currentTarget.setAttribute("aria-label", reveal ? "Ukryj hasło" : "Pokaż hasło");
  });

  loginForm.addEventListener("submit", async event => {
    event.preventDefault();
    const username = $("login-username").value.trim();
    const password = $("login-password").value;
    if (!username || !password) {
      showError($("login-error"), "Wpisz nazwę użytkownika i hasło.");
      return;
    }
    const button = $("login-submit");
    busy(button, true, "Zaloguj");
    showError($("login-error"), "");
    try {
      const result = await post("/api/auth/login", { username, password });
      if (result.second_factor) {
        challenge = result.challenge;
        methods = result.methods || [];
        if (!methods.length) throw new Error("To konto wymaga klucza dostępu (passkey), którego Siloscope nie obsługuje. Dodaj w Silo aplikację uwierzytelniającą.");
        showSecondStep();
      } else {
        location.replace(destination());
      }
    } catch (error) {
      showError($("login-error"), error.message);
      $("login-password").select();
    } finally {
      busy(button, false, "Zaloguj");
    }
  });

  secondForm.addEventListener("submit", async event => {
    event.preventDefault();
    const code = $("second-code").value.trim();
    if (!code) {
      showError($("second-error"), "Wpisz kod.");
      return;
    }
    const button = $("second-submit");
    busy(button, true, "Zweryfikuj");
    try {
      await post("/api/auth/second-factor", useRecovery ? { challenge, recovery_code: code } : { challenge, code });
      location.replace(destination());
    } catch (error) {
      showError($("second-error"), error.message);
      $("second-code").select();
    } finally {
      busy(button, false, "Zweryfikuj");
    }
  });

  $("second-switch").addEventListener("click", () => {
    useRecovery = !useRecovery;
    updateSecondStep();
  });

  $("second-restart").addEventListener("click", () => {
    challenge = "";
    secondForm.hidden = true;
    loginForm.hidden = false;
    $("login-password").value = "";
    showError($("login-error"), "");
    $("login-password").focus();
  });
})();
