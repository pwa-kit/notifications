package grpcapi_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	notificationsv1 "github.com/pwa-kit/notifications/gen/notifications/v1"
	"github.com/pwa-kit/notifications/internal/application"
	"github.com/pwa-kit/notifications/internal/config"
	"github.com/pwa-kit/notifications/internal/domain"
	"github.com/pwa-kit/notifications/internal/repository/sqlite"
	"github.com/pwa-kit/notifications/internal/transport/grpcapi"
	pushsender "github.com/pwa-kit/notifications/internal/webpush"
)

type accepted struct{}

func (accepted) Send(context.Context, domain.Application, domain.Subscription, []byte, domain.DeliveryOptions) pushsender.Outcome {
	return pushsender.OutcomeAccepted
}

func TestGRPCPublishAggregates(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "grpc.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	service := application.New(store, sqlite.SubscriptionStore{Store: store}, accepted{}, 2, 3800, logger, application.WithEndpointValidator(func(context.Context, string) error { return nil }))
	if err := service.SyncApplications(ctx, []config.Application{{Key: "app", Name: "App", Origin: "https://app.example", Scope: "/", Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	app, _ := service.Application(ctx, "app")
	for _, endpoint := range []string{"https://push.example/1", "https://push.example/2"} {
		if _, err := service.Register(ctx, app, domain.SubscriptionInput{Endpoint: endpoint, P256dh: "long-enough-p256dh", Auth: "long-auth", AllTopics: true}); err != nil {
			t.Fatal(err)
		}
	}
	lis := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	notificationsv1.RegisterNotificationsServer(server, grpcapi.New(service))
	go server.Serve(lis)
	defer server.Stop()
	conn, err := grpc.NewClient("passthrough:///bufnet", grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return lis.Dial() }), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client := notificationsv1.NewNotificationsClient(conn)
	response, err := client.Publish(ctx, &notificationsv1.PublishRequest{Application: "app", MessageId: "m1", Target: &notificationsv1.PublishRequest_Topic{Topic: "alerts"}, Notification: &notificationsv1.Notification{Title: "Hello", Body: "Body", Url: "https://app.example/item"}, Delivery: &notificationsv1.DeliveryOptions{Ttl: 60, Urgency: notificationsv1.Urgency_URGENCY_NORMAL}})
	if err != nil {
		t.Fatal(err)
	}
	if response.Matched != 2 || response.Accepted != 2 || response.Removed != 0 || response.Failed != 0 {
		t.Fatalf("unexpected response: %#v", response)
	}
}
