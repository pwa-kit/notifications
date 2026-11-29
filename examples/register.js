export async function registerForPush(application, topics = [], allTopics = true) {
  const registration = await navigator.serviceWorker.register("/service-worker.js", { scope: "/" });
  const configResponse = await fetch(`/v1/applications/${application}/config`);
  if (!configResponse.ok) throw new Error("Cannot load push configuration");
  const config = await configResponse.json();

  let subscription = await registration.pushManager.getSubscription();
  if (!subscription) {
    subscription = await registration.pushManager.subscribe({
      userVisibleOnly: true,
      applicationServerKey: base64URLToBytes(config.vapidPublicKey),
    });
  }

  const response = await fetch(`/v1/applications/${application}/subscriptions`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ subscription: subscription.toJSON(), allTopics, topics }),
  });
  if (!response.ok) throw new Error("Cannot register push subscription");
  return response.json();
}

export async function updateTopics(application, id, topics, allTopics = false) {
  const response = await fetch(`/v1/applications/${application}/subscriptions/${id}/topics`, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ allTopics, topics }),
  });
  if (!response.ok) throw new Error("Cannot update push topics");
}

function base64URLToBytes(value) {
  const padded = value.padEnd(value.length + ((4 - (value.length % 4)) % 4), "=");
  return Uint8Array.from(atob(padded.replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0));
}
