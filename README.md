# notifications

`notifications` is a small self-hosted Web Push service for multiple independent web applications. It stores applications and browser Push API subscriptions in SQLite, routes already-localized notifications by logical topic or broadcast, and delivers them using the standard Web Push protocols (RFC 8030, RFC 8291 and RFC 8292).

It deliberately has no knowledge of application domains, users, consuming systems, or delivery channels outside Web Push.

## Flow and requirements

```text
browser -- same access proxy --> HTTP API --> SQLite
   ^                                  |          |
   |                                  |       applications,
Service Worker <-- Web Push provider <+       subscriptions,
                                      |       topic choices
internal application --> gRPC Publish --> select + bounded fan-out
```

The browser-facing application must use HTTPS. Push API and Service Workers require a secure context (localhost is the development exception). Each configured application has its own persistent VAPID key pair. The gRPC listener is an internal interface and should not be exposed to the public internet.

## Run

Copy `config.example.yaml`, set the public application origin and VAPID contact subject, then run:

```sh
go run ./cmd/notifications -config ./config.yaml
```

or:

```sh
docker compose up --build
```

The default listeners are HTTP `:8080` and gRPC `:9090`. `GET /healthz` is a process liveness check. `GET /readyz` checks SQLite only. OpenTelemetry is optional: when standard `OTEL_EXPORTER_OTLP_*` environment variables include `OTEL_EXPORTER_OTLP_ENDPOINT`, traces are exported over OTLP/gRPC; otherwise the service uses the no-op provider.

## Applications

Applications are reconciled from YAML at startup:

```yaml
applications:
  - key: example       # stable routing identity, not a display name
    name: Example App
    origin: https://example.com
    scope: /
    enabled: true
```

A missing application is inserted and receives a generated VAPID pair. Later changes to `name`, `origin`, `scope`, or `enabled` update metadata without rotating keys. Removing the YAML entry does not delete or disable the database record; set `enabled: false` explicitly. `(origin, scope)` is unique across applications.

## Browser HTTP API

The committed OpenAPI contract is [`api/api-server.yaml`](api/api-server.yaml). The `ogen`-generated
client, server and schema types are published as the standalone module
`github.com/pwa-kit/notifications/pkg/rest-api`. Run `make gen` after changing the contract.

State-changing application endpoints and preflight requests require an exact `Origin` header matching the configured origin. The public configuration endpoint also validates `Origin` when the browser sends it, while allowing the header to be absent on same-origin `GET` requests. Responses never use wildcard CORS.

### Public configuration

```http
GET /v1/applications/example/config
Origin: https://example.com
```

The response contains only `application`, display `name`, Service Worker `scope`, and `vapidPublicKey`.

### Register or refresh a subscription

```http
POST /v1/applications/example/subscriptions
Content-Type: application/json
Origin: https://example.com

{
  "subscription": {
    "endpoint": "https://push-provider.example/path",
    "expirationTime": null,
    "keys": {"p256dh": "...", "auth": "..."}
  },
  "allTopics": true,
  "topics": []
}
```

`subscription` is the canonical `PushSubscriptionJSON` produced by `PushSubscription.toJSON()`. Re-registering the same endpoint for an application updates keys, expiration, `last_seen_at`, and topic settings while preserving the returned opaque ID: `{"id":"..."}`.

Change routing without creating a new browser subscription:

```http
PUT /v1/applications/example/subscriptions/OPAQUE_ID/topics
Content-Type: application/json
Origin: https://example.com

{"allTopics":false,"topics":["updates","news"]}
```

Delete is idempotent:

```http
DELETE /v1/applications/example/subscriptions/OPAQUE_ID
Origin: https://example.com
```

This deletes the server record. The browser separately calls `PushSubscription.unsubscribe()`.

See [`examples/register.js`](examples/register.js) for registration and topic updates and [`examples/service-worker.js`](examples/service-worker.js) for generic push, normal click, action click, focus, and open behavior.

## gRPC API

The committed protobuf contract is [`api/notifications/v1/notifications.proto`](api/notifications/v1/notifications.proto). A topic publish example using `grpcurl`:

Generated Go client and server types are published as the standalone module
`github.com/pwa-kit/notifications/pkg/grpc-api`, so consumers do not need to depend on the service module.

```sh
grpcurl -plaintext -import-path api -proto notifications/v1/notifications.proto -d '{
  "application":"example",
  "messageId":"request-01",
  "topic":"updates",
  "notification":{
    "title":"New item available",
    "body":"Open the application to view details",
    "url":"https://example.com/items/42",
    "lang":"en",
    "actions":[{"id":"details","title":"Details","url":"https://example.com/items/42"}]
  },
  "delivery":{"ttl":3600,"urgency":"URGENCY_NORMAL","collapseKey":"item-42"}
}' localhost:9090 notifications.v1.Notifications/Publish
```

Use `"broadcast": {}` instead of `topic` for an unconditional application-wide broadcast. The response contains only `matched`, `accepted`, `removed`, and `failed`; a failure for one provider request is an aggregate failure, not a gRPC transport error. `message_id` is for safe correlation in logs and traces and does not provide exactly-once semantics.

## Topics and delivery

Logical topics match `[a-z0-9][a-z0-9._-]{0,127}` and live in an application's namespace. `allTopics: true` matches every current and future logical topic. `allTopics: false` matches only the explicit list; an empty list temporarily receives no topic messages. Broadcast ignores topic settings. One publish request targets exactly one topic or broadcast.

A logical `topic` is not the RFC 8030 `Topic` request header. The delivery option named `collapse_key` maps to that RFC header and lets a push service replace a pending notification.

Payload JSON is versioned and contains notification options, a default URL, and an action-ID-to-URL map. It is serialized and size-checked before database selection or fan-out. Fan-out concurrency, timeout, retries, and maximum size are configurable. Network failures, `429`, and `5xx` receive bounded retries; `Retry-After` is honored with a safety cap. Provider `404`/`410` responses remove the subscription. Other configuration responses (`400`, `401`, `403`, and similar) do not. Expired subscriptions are removed before delivery. SIGINT/SIGTERM stops listeners and waits for active delivery up to `shutdown_timeout`.

Delivery is at-least-once. There is no message table, outbox, history, scheduler, inbox, or exactly-once promise.

## Security model

The HTTP API has no built-in authentication. **Origin validation is not authentication.** Deploy the browser API behind the same authenticated access proxy as the application, and keep gRPC on an internal network. Disabled applications are rejected.

Subscription endpoints and keys and VAPID private keys are secrets. They are stored in SQLite and are never included in logs, errors, metrics, traces, or publish responses. Request bodies are bounded, keys and endpoints have length limits, and only HTTPS push endpoints are accepted. Registration rejects loopback, link-local, multicast, private, and otherwise non-public destinations. Delivery resolves and checks every dial to mitigate DNS rebinding, disables proxies and redirects, and never uses provider availability for readiness.

## Persistence and backup

SQLite runs with foreign keys, WAL, and a busy timeout. Persist the entire `/data` volume and back up the database using SQLite's online backup facilities (for example `.backup` from the SQLite CLI), rather than copying only a live main file while WAL is active. Test restores.

VAPID private keys are identity-critical: losing the database loses those keys and makes existing browser subscriptions unusable. Preserve the database across restarts and include it in encrypted backups.

## Version 1 limitations

Version 1 is a single-node SQLite service. It has no HA/PostgreSQL mode, administrative CRUD API or UI, user accounts, authentication/authorization, topic ACL/catalog, VAPID rotation, provider SDKs, notification history, scheduled delivery, outbox, or SDK package. Application configuration is trusted operator input.
