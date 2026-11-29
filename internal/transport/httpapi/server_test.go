package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/pwa-kit/notifications/internal/application"
	"github.com/pwa-kit/notifications/internal/config"
	"github.com/pwa-kit/notifications/internal/domain"
	"github.com/pwa-kit/notifications/internal/repository/sqlite"
	"github.com/pwa-kit/notifications/internal/transport/httpapi"
	pushsender "github.com/pwa-kit/notifications/internal/webpush"
)

type acceptSender struct{}

func (acceptSender) Send(context.Context, domain.Application, domain.Subscription, []byte, domain.DeliveryOptions) pushsender.Outcome {
	return pushsender.OutcomeAccepted
}

func setupHTTP(t *testing.T) (http.Handler, *sqlite.Store, domain.Application) {
	t.Helper()
	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "http.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	service := application.New(store, sqlite.SubscriptionStore{Store: store}, acceptSender{}, 2, 3800, logger, application.WithEndpointValidator(func(context.Context, string) error { return nil }))
	if err := service.SyncApplications(context.Background(), []config.Application{{Key: "app", Name: "App", Origin: "https://app.example", Scope: "/", Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	app, _ := service.Application(context.Background(), "app")
	handler, err := httpapi.New(service, 1024, logger, store.Ping)
	if err != nil {
		t.Fatal(err)
	}
	return handler, store, app
}

func perform(handler http.Handler, method, path, origin string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestHTTPAPIRegistrationTopicsDeleteAndOrigin(t *testing.T) {
	handler, store, app := setupHTTP(t)
	sameOrigin := perform(handler, http.MethodGet, "/v1/applications/app/config", "", nil)
	if sameOrigin.Code != http.StatusOK {
		t.Fatalf("same-origin config status %d: %s", sameOrigin.Code, sameOrigin.Body.String())
	}
	if sameOrigin.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("same-origin config unexpectedly returned a CORS origin")
	}
	if sameOrigin.Header().Get("Vary") != "Origin" {
		t.Fatal("same-origin config response does not vary by Origin")
	}
	if rec := perform(handler, http.MethodGet, "/v1/applications/app/config", "https://evil.example", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("wrong origin status %d", rec.Code)
	}
	rec := perform(handler, http.MethodGet, "/v1/applications/app/config", "https://app.example", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("config status %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "https://app.example" {
		t.Fatal("missing exact CORS origin")
	}
	preflight := perform(handler, http.MethodOptions, "/v1/applications/app/subscriptions", "https://app.example", nil)
	if preflight.Code != http.StatusNoContent || preflight.Header().Get("Access-Control-Allow-Methods") == "" {
		t.Fatalf("preflight response %d: %v", preflight.Code, preflight.Header())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("private")) {
		t.Fatal("config leaked private data")
	}
	body := []byte(`{"subscription":{"endpoint":"https://push.example/one","expirationTime":null,"keys":{"p256dh":"long-enough-p256dh-key","auth":"long-auth-key"}},"allTopics":false,"topics":["updates"]}`)
	if rec = perform(handler, http.MethodPost, "/v1/applications/app/subscriptions", "", body); rec.Code != http.StatusForbidden {
		t.Fatalf("missing mutation origin status %d", rec.Code)
	}
	rec = perform(handler, http.MethodPost, "/v1/applications/app/subscriptions", "https://app.example", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("register status %d: %s", rec.Code, rec.Body.String())
	}
	var response struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || response.ID == "" {
		t.Fatalf("bad response: %v %q", err, rec.Body.String())
	}
	rec = perform(handler, http.MethodPut, "/v1/applications/app/subscriptions/"+response.ID+"/topics", "https://app.example", []byte(`{"allTopics":false,"topics":["news"]}`))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("topics status %d: %s", rec.Code, rec.Body.String())
	}
	list, _ := store.ForTopic(context.Background(), app.ID, "news")
	if len(list) != 1 || list[0].Endpoint != "https://push.example/one" {
		t.Fatal("topic update changed or lost subscription")
	}
	rec = perform(handler, http.MethodDelete, "/v1/applications/app/subscriptions/"+response.ID, "https://app.example", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete status %d", rec.Code)
	}
	rec = perform(handler, http.MethodDelete, "/v1/applications/app/subscriptions/"+response.ID, "https://app.example", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("idempotent delete status %d", rec.Code)
	}
}

func TestHTTPOpenAPIValidation(t *testing.T) {
	handler, _, _ := setupHTTP(t)
	rec := perform(handler, http.MethodPut, "/v1/applications/app/subscriptions/id/topics", "https://app.example", []byte(`{"allTopics":false,"topics":[],"unknown":true}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status %d: %s", rec.Code, rec.Body.String())
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/applications/app/subscriptions", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Origin", "https://app.example")
	req.Header.Set("Content-Type", "text/plain")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("content type status %d: %s", rec.Code, rec.Body.String())
	}
}

func TestHTTPBodyLimitAndReadiness(t *testing.T) {
	handler, _, _ := setupHTTP(t)
	large := bytes.Repeat([]byte("x"), 2048)
	rec := perform(handler, http.MethodPost, "/v1/applications/app/subscriptions", "https://app.example", large)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("body limit status %d", rec.Code)
	}
	rec = perform(handler, http.MethodGet, "/healthz", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	rec = perform(handler, http.MethodGet, "/readyz", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
}
