package webpush

import (
	"context"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	webpushlib "github.com/SherClockHolmes/webpush-go"
	"github.com/pwa-kit/notifications/internal/domain"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testData(t *testing.T) (domain.Application, domain.Subscription) {
	t.Helper()
	privateVAPID, publicVAPID, err := webpushlib.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	_, x, y, err := elliptic.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientPublic := elliptic.Marshal(elliptic.P256(), x, y)
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		t.Fatal(err)
	}
	return domain.Application{VAPIDPublicKey: publicVAPID, VAPIDPrivateKey: privateVAPID}, domain.Subscription{Endpoint: "https://push.example/path", P256dh: base64.RawURLEncoding.EncodeToString(clientPublic), Auth: base64.RawURLEncoding.EncodeToString(auth)}
}

func response(status int, retryAfter string) *http.Response {
	h := make(http.Header)
	if retryAfter != "" {
		h.Set("Retry-After", retryAfter)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader("provider body must not leak"))}
}

func TestStatusLifecycleAndRetry(t *testing.T) {
	tests := []struct {
		name      string
		statuses  []int
		want      Outcome
		wantCalls int
	}{
		{"accepted", []int{201}, OutcomeAccepted, 1}, {"not found", []int{404}, OutcomeRemove, 1}, {"gone", []int{410}, OutcomeRemove, 1},
		{"transient retry", []int{503, 201}, OutcomeAccepted, 2}, {"configuration retained", []int{403}, OutcomeFailed, 1}, {"bad request retained", []int{400}, OutcomeFailed, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, sub := testData(t)
			var mu sync.Mutex
			calls := 0
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				mu.Lock()
				defer mu.Unlock()
				status := tt.statuses[min(calls, len(tt.statuses)-1)]
				calls++
				return response(status, ""), nil
			})}
			service := NewWithClient("mailto:test@example.com", time.Second, 2, slog.New(slog.NewTextHandler(io.Discard, nil)), client)
			service.sleep = func(context.Context, time.Duration) error { return nil }
			got := service.Send(context.Background(), app, sub, []byte(`{"version":1}`), domain.DeliveryOptions{TTL: 60, Urgency: domain.UrgencyNormal})
			if got != tt.want || calls != tt.wantCalls {
				t.Fatalf("outcome=%v calls=%d", got, calls)
			}
		})
	}
}

func TestRetryAfterAndNetworkRetry(t *testing.T) {
	app, sub := testData(t)
	calls := 0
	var delays []time.Duration
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return response(429, "7"), nil
		}
		if calls == 2 {
			return nil, errors.New("temporary network failure")
		}
		return response(202, ""), nil
	})}
	service := NewWithClient("mailto:test@example.com", time.Second, 3, slog.New(slog.NewTextHandler(io.Discard, nil)), client)
	service.sleep = func(_ context.Context, d time.Duration) error { delays = append(delays, d); return nil }
	if got := service.Send(context.Background(), app, sub, []byte(`{"version":1}`), domain.DeliveryOptions{TTL: 60, Urgency: domain.UrgencyHigh}); got != OutcomeAccepted {
		t.Fatalf("outcome %v", got)
	}
	if calls != 3 || len(delays) != 2 || delays[0] != 7*time.Second {
		t.Fatalf("calls=%d delays=%v", calls, delays)
	}
}

func TestSSRFAndRedirectProtection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := ValidateEndpoint(ctx, "http://example.com/push"); err == nil {
		t.Fatal("accepted non-HTTPS endpoint")
	}
	if err := ValidateEndpoint(ctx, "https://127.0.0.1/push"); err == nil {
		t.Fatal("accepted loopback endpoint")
	}
	if publicIP(netip.MustParseAddr("::ffff:127.0.0.1")) {
		t.Fatal("accepted IPv4-mapped loopback")
	}
	if publicIP(netip.MustParseAddr("100.64.0.1")) {
		t.Fatal("accepted shared private address")
	}
	if _, err := secureDialContext(ctx, "tcp", "127.0.0.1:443"); err == nil {
		t.Fatal("dialed private address")
	}
	client := NewSecureHTTPClient(time.Second)
	if err := client.CheckRedirect(&http.Request{}, []*http.Request{{}}); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("redirect policy: %v", err)
	}
}
