"use strict";

// The page registers this worker with its language (?lang=de), so alerts, which
// the server words in Polish, are shown in it.
const requestedLanguage = new URL(self.location.href).searchParams.get("lang") || "";
self.I18N_LANG = /^(en|de|es|fr|pl)$/.test(requestedLanguage) ? requestedLanguage : "en";
if (self.I18N_LANG !== "pl") importScripts(`/i18n-${self.I18N_LANG}.js?v=20261225-r5`);
importScripts("/i18n.js?v=20261225-r5");

self.addEventListener("install", event => event.waitUntil(self.skipWaiting()));
self.addEventListener("activate", event => event.waitUntil(self.clients.claim()));

self.addEventListener("push", event => {
  let payload = {};
  try { payload = event.data?.json() || {}; } catch {}
  const destination = payload.url === "/?view=playing" ? payload.url : "/?view=system";
  event.waitUntil(self.registration.showNotification(I18N.translate(payload.title || "Siloscope"), {
    body: I18N.translate(payload.body || "Nowy alert Siloscope."),
    icon: "/icon-192.png?v=icon16-20260908-r1",
    tag: payload.tag || "siloscope",
    data: { url: destination },
  }));
});

self.addEventListener("notificationclick", event => {
  event.notification.close();
  const destination = new URL(event.notification.data?.url === "/?view=playing" ? "/?view=playing" : "/?view=system", self.location.origin).href;
  event.waitUntil((async () => {
    const windows = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
    for (const client of windows) {
      if (new URL(client.url).origin !== self.location.origin) continue;
      const navigated = await client.navigate(destination);
      if (navigated) { await navigated.focus(); return; }
    }
    await self.clients.openWindow(destination);
  })());
});