package sqlite_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/pwa-kit/notifications/internal/domain"
	"github.com/pwa-kit/notifications/internal/repository/sqlite"
)

func openStore(t *testing.T) *sqlite.Store {
	t.Helper()
	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func TestMigrationsApplicationsAndSubscriptions(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	app, err := store.Upsert(ctx, domain.Application{Key: "one", Name: "One", Origin: "https://one.example", Scope: "/", Enabled: true, VAPIDPublicKey: "public-1", VAPIDPrivateKey: "private-1"})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := store.Upsert(ctx, domain.Application{Key: "one", Name: "Renamed", Origin: "https://new.example", Scope: "/app", Enabled: true, VAPIDPublicKey: "replacement-public", VAPIDPrivateKey: "replacement-private"})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "Renamed" || updated.Origin != "https://new.example" {
		t.Fatalf("metadata not updated: %#v", updated)
	}
	if updated.VAPIDPublicKey != app.VAPIDPublicKey || updated.VAPIDPrivateKey != app.VAPIDPrivateKey {
		t.Fatal("VAPID keys rotated")
	}

	subs := sqlite.SubscriptionStore{Store: store}
	first, err := subs.Upsert(ctx, app.ID, domain.SubscriptionInput{Endpoint: "https://push.example/a", P256dh: "first-p256dh-value", Auth: "first-auth", AllTopics: false, Topics: []string{"updates"}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := subs.Upsert(ctx, app.ID, domain.SubscriptionInput{Endpoint: "https://push.example/a", P256dh: "second-p256dh-value", Auth: "second-auth", AllTopics: true, Topics: []string{"news"}})
	if err != nil {
		t.Fatal(err)
	}
	if first.PublicID != second.PublicID || first.ID != second.ID {
		t.Fatal("upsert did not preserve identity")
	}
	if !second.AllTopics || second.P256dh != "second-p256dh-value" || !second.LastSeenAt.After(first.LastSeenAt.Add(-time.Millisecond)) {
		t.Fatal("upsert did not refresh fields")
	}

	all, err := store.ForTopic(ctx, app.ID, "unlisted")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].PublicID != first.PublicID {
		t.Fatalf("all_topics mismatch: %d", len(all))
	}
	if err := store.UpdateTopics(ctx, app.ID, first.PublicID, false, []string{"news"}); err != nil {
		t.Fatal(err)
	}
	updates, _ := store.ForTopic(ctx, app.ID, "updates")
	news, _ := store.ForTopic(ctx, app.ID, "news")
	if len(updates) != 0 || len(news) != 1 {
		t.Fatalf("topic selection mismatch: updates=%d news=%d", len(updates), len(news))
	}
	broadcast, _ := store.ForBroadcast(ctx, app.ID)
	if len(broadcast) != 1 {
		t.Fatalf("broadcast mismatch: %d", len(broadcast))
	}
}

func TestSubscriptionsAreIsolatedByApplication(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	subs := sqlite.SubscriptionStore{Store: store}
	a, _ := store.Upsert(ctx, domain.Application{Key: "a", Name: "A", Origin: "https://a.example", Scope: "/", Enabled: true, VAPIDPublicKey: "pa", VAPIDPrivateKey: "sa"})
	b, _ := store.Upsert(ctx, domain.Application{Key: "b", Name: "B", Origin: "https://b.example", Scope: "/", Enabled: true, VAPIDPublicKey: "pb", VAPIDPrivateKey: "sb"})
	sa, err := subs.Upsert(ctx, a.ID, domain.SubscriptionInput{Endpoint: "https://push.example/shared", P256dh: "p256dh-value-a", Auth: "auth-key-a", AllTopics: true})
	if err != nil {
		t.Fatal(err)
	}
	sb, err := subs.Upsert(ctx, b.ID, domain.SubscriptionInput{Endpoint: "https://push.example/shared", P256dh: "p256dh-value-b", Auth: "auth-key-b", AllTopics: true})
	if err != nil {
		t.Fatal(err)
	}
	if sa.PublicID == sb.PublicID {
		t.Fatal("applications share subscription identity")
	}
	listA, _ := store.ForBroadcast(ctx, a.ID)
	listB, _ := store.ForBroadcast(ctx, b.ID)
	if len(listA) != 1 || len(listB) != 1 || listA[0].ApplicationID == listB[0].ApplicationID {
		t.Fatal("application isolation failed")
	}
}

func TestDatabaseReopenPreservesKeysAndRunsMigrationsOnce(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "restart.db")
	first, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	created, err := first.Upsert(ctx, domain.Application{Key: "stable", Name: "Before", Origin: "https://before.example", Scope: "/", Enabled: true, VAPIDPublicKey: "public-stable", VAPIDPrivateKey: "private-stable"})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	loaded, err := second.ByKey(ctx, "stable")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.VAPIDPublicKey != created.VAPIDPublicKey || loaded.VAPIDPrivateKey != created.VAPIDPrivateKey {
		t.Fatal("keys were not preserved across restart")
	}
}

func TestExpiredSubscriptionsAreDeleted(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	subs := sqlite.SubscriptionStore{Store: store}
	app, err := store.Upsert(ctx, domain.Application{Key: "expiry", Name: "Expiry", Origin: "https://expiry.example", Scope: "/", Enabled: true, VAPIDPublicKey: "p", VAPIDPrivateKey: "s"})
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Minute)
	future := time.Now().Add(time.Minute)
	if _, err := subs.Upsert(ctx, app.ID, domain.SubscriptionInput{Endpoint: "https://push.example/past", P256dh: "past-p256dh-value", Auth: "past-auth", ExpirationTime: &past, AllTopics: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := subs.Upsert(ctx, app.ID, domain.SubscriptionInput{Endpoint: "https://push.example/future", P256dh: "future-p256dh-value", Auth: "future-auth", ExpirationTime: &future, AllTopics: true}); err != nil {
		t.Fatal(err)
	}
	removed, err := store.DeleteExpired(ctx, app.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed %d", removed)
	}
	remaining, _ := store.ForBroadcast(ctx, app.ID)
	if len(remaining) != 1 || remaining[0].Endpoint != "https://push.example/future" {
		t.Fatal("wrong expiration cleanup")
	}
}
