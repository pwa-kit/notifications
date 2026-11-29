package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	webpushlib "github.com/SherClockHolmes/webpush-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/pwa-kit/notifications/internal/config"
	"github.com/pwa-kit/notifications/internal/domain"
	"github.com/pwa-kit/notifications/internal/repository"
	pushsender "github.com/pwa-kit/notifications/internal/webpush"
)

type Service struct {
	apps             repository.Applications
	subs             repository.Subscriptions
	sender           pushsender.Sender
	concurrency      int
	maxPayload       int
	logger           *slog.Logger
	tracer           trace.Tracer
	deliveryMu       sync.Mutex
	deliveryCount    int
	deliveryZero     chan struct{}
	validateEndpoint func(context.Context, string) error
}

type Option func(*Service)

func WithEndpointValidator(validator func(context.Context, string) error) Option {
	return func(s *Service) { s.validateEndpoint = validator }
}

func New(apps repository.Applications, subs repository.Subscriptions, sender pushsender.Sender, concurrency, maxPayload int, logger *slog.Logger, options ...Option) *Service {
	zero := make(chan struct{})
	close(zero)
	s := &Service{apps: apps, subs: subs, sender: sender, concurrency: concurrency, maxPayload: maxPayload, logger: logger, tracer: otel.Tracer("notifications/publish"), validateEndpoint: pushsender.ValidateEndpoint, deliveryZero: zero}
	for _, option := range options {
		option(s)
	}
	return s
}

func (s *Service) SyncApplications(ctx context.Context, configured []config.Application) error {
	for _, item := range configured {
		app, err := s.apps.ByKey(ctx, item.Key)
		if errors.Is(err, repository.ErrNotFound) {
			privateKey, publicKey, keyErr := webpushlib.GenerateVAPIDKeys()
			if keyErr != nil {
				return fmt.Errorf("generate VAPID keys for application %q: %w", item.Key, keyErr)
			}
			app = domain.Application{Key: item.Key, VAPIDPublicKey: publicKey, VAPIDPrivateKey: privateKey}
		} else if err != nil {
			return err
		}
		app.Name, app.Origin, app.Scope, app.Enabled = item.Name, item.Origin, item.Scope, item.Enabled
		if _, err := s.apps.Upsert(ctx, app); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) Application(ctx context.Context, key string) (domain.Application, error) {
	app, err := s.apps.ByKey(ctx, key)
	if errors.Is(err, repository.ErrNotFound) {
		return domain.Application{}, ErrApplicationNotFound
	}
	if err != nil {
		return domain.Application{}, err
	}
	if !app.Enabled {
		return domain.Application{}, ErrApplicationDisabled
	}
	return app, nil
}

func (s *Service) Register(ctx context.Context, app domain.Application, in domain.SubscriptionInput) (domain.Subscription, error) {
	if err := domain.ValidateTopics(in.Topics); err != nil || len(in.Endpoint) > 4096 || len(in.P256dh) > 512 || len(in.Auth) > 256 || len(in.P256dh) < 16 || len(in.Auth) < 8 {
		return domain.Subscription{}, ErrInvalidArgument
	}
	if err := domain.ValidatePushEndpoint(in.Endpoint); err != nil {
		return domain.Subscription{}, ErrInvalidArgument
	}
	if err := s.validateEndpoint(ctx, in.Endpoint); err != nil {
		return domain.Subscription{}, ErrInvalidArgument
	}
	return s.subs.Upsert(ctx, app.ID, in)
}

func (s *Service) UpdateTopics(ctx context.Context, app domain.Application, id string, all bool, topics []string) error {
	if err := domain.ValidateTopics(topics); err != nil {
		return ErrInvalidArgument
	}
	return s.subs.UpdateTopics(ctx, app.ID, id, all, topics)
}

func (s *Service) Delete(ctx context.Context, app domain.Application, id string) error {
	return s.subs.Delete(ctx, app.ID, id)
}

type payload struct {
	Version      int                 `json:"version"`
	Notification notificationPayload `json:"notification"`
	DefaultURL   string              `json:"defaultUrl"`
	ActionURLs   map[string]string   `json:"actionUrls,omitempty"`
}
type notificationPayload struct {
	Title   string          `json:"title"`
	Body    string          `json:"body,omitempty"`
	Icon    *string         `json:"icon,omitempty"`
	Badge   *string         `json:"badge,omitempty"`
	Tag     *string         `json:"tag,omitempty"`
	Lang    *string         `json:"lang,omitempty"`
	Actions []actionPayload `json:"actions,omitempty"`
}
type actionPayload struct {
	Action string `json:"action"`
	Title  string `json:"title"`
}

func (s *Service) Publish(ctx context.Context, req domain.PublishRequest) (domain.PublishResult, error) {
	ctx, span := s.tracer.Start(ctx, "publish", trace.WithAttributes(attribute.String("application", req.Application), attribute.String("topic", req.Target.Topic), attribute.Bool("broadcast", req.Target.Broadcast)))
	defer span.End()
	app, err := s.Application(ctx, req.Application)
	if err != nil {
		return domain.PublishResult{}, err
	}
	if req.Target.Broadcast == (req.Target.Topic != "") {
		return domain.PublishResult{}, ErrInvalidArgument
	}
	if len(req.MessageID) > 128 {
		return domain.PublishResult{}, ErrInvalidArgument
	}
	if req.Target.Topic != "" && !domain.ValidTopic(req.Target.Topic) {
		return domain.PublishResult{}, ErrInvalidArgument
	}
	if err := domain.ValidateNotification(req.Notification); err != nil {
		return domain.PublishResult{}, ErrInvalidArgument
	}
	if req.Delivery.Urgency == "" {
		req.Delivery.Urgency = domain.UrgencyNormal
	}
	if req.Delivery.Urgency != domain.UrgencyVeryLow && req.Delivery.Urgency != domain.UrgencyLow && req.Delivery.Urgency != domain.UrgencyNormal && req.Delivery.Urgency != domain.UrgencyHigh {
		return domain.PublishResult{}, ErrInvalidArgument
	}
	if req.Delivery.CollapseKey != nil && !domain.ValidCollapseKey(*req.Delivery.CollapseKey) {
		return domain.PublishResult{}, ErrInvalidArgument
	}
	body, err := marshalPayload(req.Notification)
	if err != nil {
		return domain.PublishResult{}, fmt.Errorf("marshal payload: %w", err)
	}
	if len(body) > s.maxPayload {
		return domain.PublishResult{}, ErrPayloadTooLarge
	}
	removedExpired, err := s.subs.DeleteExpired(ctx, app.ID, time.Now().UTC())
	if err != nil {
		return domain.PublishResult{}, err
	}
	var subscriptions []domain.Subscription
	if req.Target.Broadcast {
		subscriptions, err = s.subs.ForBroadcast(ctx, app.ID)
	} else {
		subscriptions, err = s.subs.ForTopic(ctx, app.ID, req.Target.Topic)
	}
	if err != nil {
		return domain.PublishResult{}, err
	}
	result := domain.PublishResult{Matched: uint64(len(subscriptions)), Removed: uint64(removedExpired)}
	s.beginDelivery()
	defer s.endDelivery()
	ctx, fanoutSpan := s.tracer.Start(ctx, "fan-out", trace.WithAttributes(attribute.Int("matched", len(subscriptions))))
	defer fanoutSpan.End()
	sem := make(chan struct{}, s.concurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var systemErr error
	for _, sub := range subscriptions {
		sub := sub
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				mu.Lock()
				result.Failed++
				mu.Unlock()
				return
			}
			outcome := s.sender.Send(ctx, app, sub, body, req.Delivery)
			mu.Lock()
			defer mu.Unlock()
			switch outcome {
			case pushsender.OutcomeAccepted:
				result.Accepted++
			case pushsender.OutcomeRemove:
				if err := s.subs.DeleteByID(ctx, sub.ID); err != nil {
					result.Failed++
					if systemErr == nil {
						systemErr = err
					}
					s.logger.ErrorContext(ctx, "failed to remove invalid subscription", "application", app.Key)
				} else {
					result.Removed++
				}
			default:
				result.Failed++
			}
		}()
	}
	wg.Wait()
	span.SetAttributes(attribute.Int64("matched", int64(result.Matched)), attribute.Int64("accepted", int64(result.Accepted)), attribute.Int64("removed", int64(result.Removed)), attribute.Int64("failed", int64(result.Failed)))
	s.logger.InfoContext(ctx, "notification published", "application", app.Key, "topic", req.Target.Topic, "broadcast", req.Target.Broadcast, "message_id", req.MessageID, "matched", result.Matched, "accepted", result.Accepted, "removed", result.Removed, "failed", result.Failed)
	if systemErr != nil {
		return result, fmt.Errorf("update subscriptions after delivery: %w", systemErr)
	}
	return result, nil
}

func marshalPayload(n domain.Notification) ([]byte, error) {
	p := payload{Version: 1, Notification: notificationPayload{Title: n.Title, Body: n.Body, Icon: n.Icon, Badge: n.Badge, Tag: n.Tag, Lang: n.Lang}, DefaultURL: n.URL}
	for _, action := range n.Actions {
		p.Notification.Actions = append(p.Notification.Actions, actionPayload{Action: action.ID, Title: action.Title})
		if p.ActionURLs == nil {
			p.ActionURLs = map[string]string{}
		}
		p.ActionURLs[action.ID] = action.URL
	}
	return json.Marshal(p)
}

func (s *Service) Wait(ctx context.Context) error {
	s.deliveryMu.Lock()
	done := s.deliveryZero
	s.deliveryMu.Unlock()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) beginDelivery() {
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
	if s.deliveryCount == 0 {
		s.deliveryZero = make(chan struct{})
	}
	s.deliveryCount++
}

func (s *Service) endDelivery() {
	s.deliveryMu.Lock()
	defer s.deliveryMu.Unlock()
	s.deliveryCount--
	if s.deliveryCount == 0 {
		close(s.deliveryZero)
	}
}
