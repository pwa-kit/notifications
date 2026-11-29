self.addEventListener("push", (event) => {
  event.waitUntil((async () => {
    const payload = event.data?.json();
    if (!payload || payload.version !== 1) return;
    const options = {
      ...payload.notification,
      data: { defaultUrl: payload.defaultUrl, actionUrls: payload.actionUrls || {} },
    };
    delete options.title;
    await self.registration.showNotification(payload.notification.title, options);
  })());
});

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  const data = event.notification.data || {};
  const target = (event.action && data.actionUrls?.[event.action]) || data.defaultUrl;
  if (!target) return;
  event.waitUntil((async () => {
    const targetURL = new URL(target, self.location.origin).href;
    const windows = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
    for (const client of windows) {
      if (new URL(client.url).origin === new URL(targetURL).origin) {
        await client.focus();
        if ("navigate" in client) await client.navigate(targetURL);
        return;
      }
    }
    await self.clients.openWindow(targetURL);
  })());
});
