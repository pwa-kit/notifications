package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/doug-martin/goqu/v9"
	_ "modernc.org/sqlite"

	"github.com/pwa-kit/notifications/internal/domain"
	"github.com/pwa-kit/notifications/internal/repository"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct {
	db      *sql.DB
	dialect goqu.DialectWrapper
}

func Open(ctx context.Context, path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db.SetMaxOpenConns(8)
	s := &Store{db: db, dialect: goqu.Dialect("sqlite3")}
	if err := s.Migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error                   { return s.db.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
		return fmt.Errorf("create migration table: %w", err)
	}
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		var applied int
		if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations WHERE name = ?", entry.Name()).Scan(&applied); err != nil {
			return fmt.Errorf("check migration %s: %w", entry.Name(), err)
		}
		if applied != 0 {
			continue
		}
		body, err := migrations.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return fmt.Errorf("read migration: %w", err)
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %s: %w", entry.Name(), err)
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("apply migration %s: %w", entry.Name(), err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migrations(name, applied_at) VALUES(?, ?)", entry.Name(), time.Now().UTC().UnixMilli()); err != nil {
			tx.Rollback()
			return fmt.Errorf("record migration %s: %w", entry.Name(), err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %s: %w", entry.Name(), err)
		}
	}
	return nil
}

func (s *Store) Upsert(ctx context.Context, app domain.Application) (domain.Application, error) {
	now := time.Now().UTC()
	q, args, _ := s.dialect.Insert("applications").Prepared(true).Rows(goqu.Record{
		"key": app.Key, "name": app.Name, "origin": app.Origin, "scope": app.Scope, "enabled": app.Enabled,
		"vapid_public_key": app.VAPIDPublicKey, "vapid_private_key": app.VAPIDPrivateKey,
		"created_at": now.UnixMilli(), "updated_at": now.UnixMilli(),
	}).OnConflict(goqu.DoUpdate("key", goqu.Record{
		"name": goqu.I("excluded.name"), "origin": goqu.I("excluded.origin"), "scope": goqu.I("excluded.scope"),
		"enabled": goqu.I("excluded.enabled"), "updated_at": now.UnixMilli(),
	})).ToSQL()
	if _, err := s.db.ExecContext(ctx, q, args...); err != nil {
		return domain.Application{}, fmt.Errorf("upsert application: %w", err)
	}
	return s.ByKey(ctx, app.Key)
}

func (s *Store) ByKey(ctx context.Context, key string) (domain.Application, error) {
	q, args, _ := s.dialect.From("applications").Prepared(true).Select("id", "key", "name", "origin", "scope", "enabled", "vapid_public_key", "vapid_private_key", "created_at", "updated_at").Where(goqu.Ex{"key": key}).ToSQL()
	var app domain.Application
	var created, updated int64
	err := s.db.QueryRowContext(ctx, q, args...).Scan(&app.ID, &app.Key, &app.Name, &app.Origin, &app.Scope, &app.Enabled, &app.VAPIDPublicKey, &app.VAPIDPrivateKey, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Application{}, repository.ErrNotFound
	}
	if err != nil {
		return domain.Application{}, fmt.Errorf("get application: %w", err)
	}
	app.CreatedAt, app.UpdatedAt = fromMillis(created), fromMillis(updated)
	return app, nil
}

func (s *Store) UpsertSubscription(ctx context.Context, applicationID int64, in domain.SubscriptionInput) (domain.Subscription, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Subscription{}, fmt.Errorf("begin subscription upsert: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	hash := sha256.Sum256([]byte(in.Endpoint))
	publicID, err := randomID()
	if err != nil {
		return domain.Subscription{}, err
	}
	var expiration any
	if in.ExpirationTime != nil {
		expiration = in.ExpirationTime.UnixMilli()
	}
	q, args, _ := s.dialect.Insert("subscriptions").Prepared(true).Rows(goqu.Record{
		"public_id": publicID, "application_id": applicationID, "endpoint": in.Endpoint, "endpoint_hash": hash[:],
		"p256dh": in.P256dh, "auth": in.Auth, "expiration_time": expiration, "all_topics": in.AllTopics,
		"last_seen_at": now.UnixMilli(), "created_at": now.UnixMilli(), "updated_at": now.UnixMilli(),
	}).OnConflict(goqu.DoUpdate("application_id,endpoint_hash", goqu.Record{
		"endpoint": goqu.I("excluded.endpoint"), "p256dh": goqu.I("excluded.p256dh"), "auth": goqu.I("excluded.auth"),
		"expiration_time": goqu.I("excluded.expiration_time"), "all_topics": goqu.I("excluded.all_topics"),
		"last_seen_at": now.UnixMilli(), "updated_at": now.UnixMilli(),
	})).ToSQL()
	var id int64
	var savedPublicID string
	if err := tx.QueryRowContext(ctx, q+" RETURNING id, public_id", args...).Scan(&id, &savedPublicID); err != nil {
		return domain.Subscription{}, fmt.Errorf("upsert subscription: %w", err)
	}
	if err := replaceTopics(ctx, tx, id, in.Topics); err != nil {
		return domain.Subscription{}, err
	}
	if err := tx.Commit(); err != nil {
		return domain.Subscription{}, fmt.Errorf("commit subscription: %w", err)
	}
	return domain.Subscription{ID: id, PublicID: savedPublicID, ApplicationID: applicationID, Endpoint: in.Endpoint, EndpointHash: hash[:], P256dh: in.P256dh, Auth: in.Auth, ExpirationTime: in.ExpirationTime, AllTopics: in.AllTopics, Topics: append([]string(nil), in.Topics...), LastSeenAt: now}, nil
}

// Upsert satisfies repository.Subscriptions while keeping the public method name concise.
func (s *Store) UpsertSub(ctx context.Context, applicationID int64, in domain.SubscriptionInput) (domain.Subscription, error) {
	return s.UpsertSubscription(ctx, applicationID, in)
}

func (s *Store) UpdateTopics(ctx context.Context, applicationID int64, publicID string, all bool, topics []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin topic update: %w", err)
	}
	defer tx.Rollback()
	var id int64
	if err := tx.QueryRowContext(ctx, "SELECT id FROM subscriptions WHERE application_id = ? AND public_id = ?", applicationID, publicID).Scan(&id); errors.Is(err, sql.ErrNoRows) {
		return repository.ErrNotFound
	} else if err != nil {
		return fmt.Errorf("find subscription: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE subscriptions SET all_topics = ?, updated_at = ? WHERE id = ?", all, time.Now().UTC().UnixMilli(), id); err != nil {
		return fmt.Errorf("update topic mode: %w", err)
	}
	if err := replaceTopics(ctx, tx, id, topics); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit topic update: %w", err)
	}
	return nil
}

func replaceTopics(ctx context.Context, tx *sql.Tx, id int64, topics []string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM subscription_topics WHERE subscription_id = ?", id); err != nil {
		return fmt.Errorf("clear topics: %w", err)
	}
	for _, topic := range topics {
		if _, err := tx.ExecContext(ctx, "INSERT INTO subscription_topics(subscription_id, topic) VALUES(?, ?)", id, topic); err != nil {
			return fmt.Errorf("insert topic: %w", err)
		}
	}
	return nil
}

func (s *Store) Delete(ctx context.Context, applicationID int64, publicID string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM subscriptions WHERE application_id = ? AND public_id = ?", applicationID, publicID)
	if err != nil {
		return fmt.Errorf("delete subscription: %w", err)
	}
	return nil
}

func (s *Store) DeleteByID(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM subscriptions WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("delete invalid subscription: %w", err)
	}
	return nil
}

func (s *Store) DeleteExpired(ctx context.Context, applicationID int64, now time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, "DELETE FROM subscriptions WHERE application_id = ? AND expiration_time IS NOT NULL AND expiration_time <= ?", applicationID, now.UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("delete expired subscriptions: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (s *Store) ForTopic(ctx context.Context, applicationID int64, topic string) ([]domain.Subscription, error) {
	return s.querySubscriptions(ctx, `SELECT DISTINCT s.id, s.public_id, s.application_id, s.endpoint, s.endpoint_hash, s.p256dh, s.auth, s.expiration_time, s.all_topics, s.last_seen_at, s.created_at, s.updated_at FROM subscriptions s LEFT JOIN subscription_topics t ON t.subscription_id = s.id WHERE s.application_id = ? AND (s.all_topics = 1 OR t.topic = ?)`, applicationID, topic)
}

func (s *Store) ForBroadcast(ctx context.Context, applicationID int64) ([]domain.Subscription, error) {
	return s.querySubscriptions(ctx, `SELECT id, public_id, application_id, endpoint, endpoint_hash, p256dh, auth, expiration_time, all_topics, last_seen_at, created_at, updated_at FROM subscriptions WHERE application_id = ?`, applicationID)
}

func (s *Store) querySubscriptions(ctx context.Context, q string, args ...any) ([]domain.Subscription, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query subscriptions: %w", err)
	}
	defer rows.Close()
	var out []domain.Subscription
	for rows.Next() {
		var sub domain.Subscription
		var expiration sql.NullInt64
		var lastSeen, created, updated int64
		if err := rows.Scan(&sub.ID, &sub.PublicID, &sub.ApplicationID, &sub.Endpoint, &sub.EndpointHash, &sub.P256dh, &sub.Auth, &expiration, &sub.AllTopics, &lastSeen, &created, &updated); err != nil {
			return nil, fmt.Errorf("scan subscription: %w", err)
		}
		if expiration.Valid {
			t := fromMillis(expiration.Int64)
			sub.ExpirationTime = &t
		}
		sub.LastSeenAt, sub.CreatedAt, sub.UpdatedAt = fromMillis(lastSeen), fromMillis(created), fromMillis(updated)
		out = append(out, sub)
	}
	return out, rows.Err()
}

func fromMillis(v int64) time.Time { return time.UnixMilli(v).UTC() }

func randomID() (string, error) {
	b := make([]byte, 24)
	if _, err := cryptoRead(b); err != nil {
		return "", fmt.Errorf("generate public ID: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
