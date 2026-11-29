package application_test

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pwa-kit/notifications/internal/application"
	"github.com/pwa-kit/notifications/internal/config"
	"github.com/pwa-kit/notifications/internal/domain"
	"github.com/pwa-kit/notifications/internal/repository/sqlite"
	pushsender "github.com/pwa-kit/notifications/internal/webpush"
)

type fakeSender struct {
	mu       sync.Mutex
	outcomes map[string]pushsender.Outcome
	sent     []string
	block    <-chan struct{}
}

func (f *fakeSender) Send(ctx context.Context, _ domain.Application, sub domain.Subscription, _ []byte, _ domain.DeliveryOptions) pushsender.Outcome {
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return pushsender.OutcomeFailed
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, sub.Endpoint)
	if outcome, ok := f.outcomes[sub.Endpoint]; ok {
		return outcome
	}
	return pushsender.OutcomeAccepted
}

func setup(t *testing.T, sender pushsender.Sender, maxPayload int) (*application.Service, *sqlite.Store, domain.Application) {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	service := application.New(store, sqlite.SubscriptionStore{Store: store}, sender, 2, maxPayload, logger, application.WithEndpointValidator(func(context.Context, string) error { return nil }))
	if err := service.SyncApplications(ctx, []config.Application{{Key: "app", Name: "App", Origin: "https://app.example", Scope: "/", Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	app, err := service.Application(ctx, "app")
	if err != nil {
		t.Fatal(err)
	}
	return service, store, app
}

func addSub(t *testing.T, service *application.Service, app domain.Application, endpoint string, all bool, topics []string) domain.Subscription {
	t.Helper()
	sub, err := service.Register(context.Background(), app, domain.SubscriptionInput{Endpoint: endpoint, P256dh: "long-enough-p256dh-key", Auth: "long-auth-key", AllTopics: all, Topics: topics})
	if err != nil {
		t.Fatal(err)
	}
	return sub
}

func request(topic string, broadcast bool) domain.PublishRequest {
	return domain.PublishRequest{Application: "app", MessageID: "m1", Target: domain.PublishTarget{Topic: topic, Broadcast: broadcast}, Notification: domain.Notification{Title: "Hello", Body: "Body", URL: "https://app.example/item"}, Delivery: domain.DeliveryOptions{TTL: 60, Urgency: domain.UrgencyNormal}}
}

func TestApplicationKeysSurviveSyncAndMetadataUpdate(t *testing.T) {
	sender := &fakeSender{}
	service, _, first := setup(t, sender, 3800)
	if first.VAPIDPrivateKey == "" || first.VAPIDPublicKey == "" {
		t.Fatal("missing generated VAPID keys")
	}
	if err := service.SyncApplications(context.Background(), []config.Application{{Key: "app", Name: "Renamed", Origin: "https://new.example", Scope: "/new", Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	second, err := service.Application(context.Background(), "app")
	if err != nil {
		t.Fatal(err)
	}
	if second.Name != "Renamed" || second.Origin != "https://new.example" || second.Scope != "/new" {
		t.Fatal("metadata not updated")
	}
	if first.VAPIDPrivateKey != second.VAPIDPrivateKey || first.VAPIDPublicKey != second.VAPIDPublicKey {
		t.Fatal("keys changed")
	}
}

func TestTopicBroadcastAndRemovalLifecycle(t *testing.T) {
	fake := &fakeSender{outcomes: map[string]pushsender.Outcome{"https://push.example/remove": pushsender.OutcomeRemove, "https://push.example/fail": pushsender.OutcomeFailed}}
	service, store, app := setup(t, fake, 3800)
	addSub(t, service, app, "https://push.example/all", true, nil)
	addSub(t, service, app, "https://push.example/updates", false, []string{"updates"})
	addSub(t, service, app, "https://push.example/other", false, []string{"other"})
	addSub(t, service, app, "https://push.example/remove", false, []string{"updates"})
	addSub(t, service, app, "https://push.example/fail", false, []string{"updates"})
	result, err := service.Publish(context.Background(), request("updates", false))
	if err != nil {
		t.Fatal(err)
	}
	if result.Matched != 4 || result.Accepted != 2 || result.Removed != 1 || result.Failed != 1 {
		t.Fatalf("unexpected aggregates: %#v", result)
	}
	remaining, _ := store.ForBroadcast(context.Background(), app.ID)
	if len(remaining) != 4 {
		t.Fatalf("only 404/410 outcome should remove: %d", len(remaining))
	}
	result, err = service.Publish(context.Background(), request("", true))
	if err != nil {
		t.Fatal(err)
	}
	if result.Matched != 4 {
		t.Fatalf("broadcast matched %d", result.Matched)
	}
}

func TestTopicUpdateDoesNotChangePushSubscription(t *testing.T) {
	service, store, app := setup(t, &fakeSender{}, 3800)
	sub := addSub(t, service, app, "https://push.example/stable", false, []string{"old"})
	if err := service.UpdateTopics(context.Background(), app, sub.PublicID, false, []string{"new"}); err != nil {
		t.Fatal(err)
	}
	list, _ := store.ForTopic(context.Background(), app.ID, "new")
	if len(list) != 1 || list[0].Endpoint != sub.Endpoint || list[0].P256dh != sub.P256dh || list[0].Auth != sub.Auth {
		t.Fatal("PushSubscription changed during topic update")
	}
}

func TestPayloadLimitIsCheckedBeforeFanout(t *testing.T) {
	fake := &fakeSender{}
	service, _, app := setup(t, fake, 32)
	addSub(t, service, app, "https://push.example/a", true, nil)
	_, err := service.Publish(context.Background(), request("updates", false))
	if err != application.ErrPayloadTooLarge {
		t.Fatalf("expected payload limit, got %v", err)
	}
	if len(fake.sent) != 0 {
		t.Fatal("fanout started before size validation")
	}
}

func TestGracefulWaitTracksDelivery(t *testing.T) {
	release := make(chan struct{})
	fake := &fakeSender{block: release}
	service, _, app := setup(t, fake, 3800)
	addSub(t, service, app, "https://push.example/a", true, nil)
	done := make(chan struct{})
	go func() { _, _ = service.Publish(context.Background(), request("updates", false)); close(done) }()
	time.Sleep(20 * time.Millisecond)
	short, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if service.Wait(short) == nil {
		t.Fatal("wait returned while delivery active")
	}
	close(release)
	<-done
	ctx, cancel2 := context.WithTimeout(context.Background(), time.Second)
	defer cancel2()
	if err := service.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}
