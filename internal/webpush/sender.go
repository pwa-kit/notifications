package webpush

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/pwa-kit/notifications/internal/domain"
)

type Outcome int

const (
	OutcomeFailed Outcome = iota
	OutcomeAccepted
	OutcomeRemove
)

type Sender interface {
	Send(context.Context, domain.Application, domain.Subscription, []byte, domain.DeliveryOptions) Outcome
}

type Service struct {
	client     *http.Client
	subject    string
	timeout    time.Duration
	maxRetries int
	logger     *slog.Logger
	sleep      func(context.Context, time.Duration) error
}

func New(subject string, timeout time.Duration, maxRetries int, logger *slog.Logger) *Service {
	return &Service{
		client: NewSecureHTTPClient(timeout), subject: subject, timeout: timeout, maxRetries: maxRetries, logger: logger,
		sleep: func(ctx context.Context, d time.Duration) error {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		},
	}
}

func NewWithClient(subject string, timeout time.Duration, maxRetries int, logger *slog.Logger, client *http.Client) *Service {
	s := New(subject, timeout, maxRetries, logger)
	s.client = client
	return s
}

func (s *Service) Send(ctx context.Context, app domain.Application, sub domain.Subscription, payload []byte, options domain.DeliveryOptions) Outcome {
	wpSub := &webpush.Subscription{Endpoint: sub.Endpoint, Keys: webpush.Keys{P256dh: sub.P256dh, Auth: sub.Auth}}
	wpOpts := &webpush.Options{HTTPClient: s.client, Subscriber: s.subject, TTL: int(options.TTL), VAPIDPublicKey: app.VAPIDPublicKey, VAPIDPrivateKey: app.VAPIDPrivateKey}
	if options.CollapseKey != nil {
		wpOpts.Topic = *options.CollapseKey
	}
	wpOpts.Urgency = webpush.Urgency(options.Urgency)
	for attempt := 0; ; attempt++ {
		requestCtx, cancel := context.WithTimeout(ctx, s.timeout)
		resp, err := webpush.SendNotificationWithContext(requestCtx, payload, wpSub, wpOpts)
		cancel()
		if err != nil && resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		if err == nil && resp != nil {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return OutcomeAccepted
			}
			if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
				return OutcomeRemove
			}
			if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500) && attempt < s.maxRetries {
				if s.sleep(ctx, retryDelay(resp.Header.Get("Retry-After"), attempt)) != nil {
					return OutcomeFailed
				}
				continue
			}
			s.logger.WarnContext(ctx, "push provider rejected delivery", "status", resp.StatusCode, "attempt", attempt+1)
			return OutcomeFailed
		}
		if attempt >= s.maxRetries {
			s.logger.WarnContext(ctx, "push delivery network failure", "attempts", attempt+1, "error_type", fmt.Sprintf("%T", err))
			return OutcomeFailed
		}
		if s.sleep(ctx, retryDelay("", attempt)) != nil {
			return OutcomeFailed
		}
	}
}

func retryDelay(header string, attempt int) time.Duration {
	if header != "" {
		if seconds, err := strconv.Atoi(strings.TrimSpace(header)); err == nil && seconds >= 0 {
			d := time.Duration(seconds) * time.Second
			if d > 30*time.Second {
				return 30 * time.Second
			}
			return d
		}
		if t, err := http.ParseTime(header); err == nil {
			d := time.Until(t)
			if d < 0 {
				return 0
			}
			if d > 30*time.Second {
				return 30 * time.Second
			}
			return d
		}
	}
	base := 100 * time.Millisecond * time.Duration(1<<min(attempt, 5))
	return base + time.Duration(rand.IntN(100))*time.Millisecond
}

func NewSecureHTTPClient(timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = secureDialContext
	return &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func ValidateEndpoint(ctx context.Context, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return errors.New("invalid push endpoint")
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	if _, err := strconv.Atoi(port); err != nil {
		return errors.New("invalid push endpoint")
	}
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", u.Hostname())
	if err != nil {
		return errors.New("push endpoint cannot be resolved")
	}
	if len(addresses) == 0 {
		return errors.New("push endpoint has no addresses")
	}
	for _, ip := range addresses {
		if !publicIP(ip) {
			return errors.New("push endpoint resolves to a forbidden address")
		}
	}
	return nil
}

func secureDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errors.New("invalid destination")
	}
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, errors.New("destination resolution failed")
	}
	var dialer net.Dialer
	for _, ip := range addresses {
		if !publicIP(ip) {
			continue
		}
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, errors.New("destination has no reachable public address")
}

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, prefix := range forbiddenPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

var forbiddenPrefixes = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001:2::/48"), netip.MustParsePrefix("2001:db8::/32"),
}
