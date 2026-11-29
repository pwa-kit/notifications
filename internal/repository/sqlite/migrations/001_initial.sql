CREATE TABLE IF NOT EXISTS applications (
    id INTEGER PRIMARY KEY,
    key TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    origin TEXT NOT NULL,
    scope TEXT NOT NULL,
    enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    vapid_public_key TEXT NOT NULL,
    vapid_private_key TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    UNIQUE(origin, scope)
);

CREATE TABLE IF NOT EXISTS subscriptions (
    id INTEGER PRIMARY KEY,
    public_id TEXT NOT NULL UNIQUE,
    application_id INTEGER NOT NULL REFERENCES applications(id) ON DELETE CASCADE,
    endpoint TEXT NOT NULL,
    endpoint_hash BLOB NOT NULL,
    p256dh TEXT NOT NULL,
    auth TEXT NOT NULL,
    expiration_time INTEGER,
    all_topics INTEGER NOT NULL CHECK (all_topics IN (0, 1)),
    last_seen_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    UNIQUE(application_id, endpoint_hash)
);

CREATE TABLE IF NOT EXISTS subscription_topics (
    subscription_id INTEGER NOT NULL REFERENCES subscriptions(id) ON DELETE CASCADE,
    topic TEXT NOT NULL,
    PRIMARY KEY(subscription_id, topic)
);

CREATE INDEX IF NOT EXISTS subscriptions_application_id_idx ON subscriptions(application_id);
CREATE INDEX IF NOT EXISTS subscription_topics_topic_idx ON subscription_topics(topic, subscription_id);
