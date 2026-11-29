package grpcapi

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	notificationsv1 "github.com/pwa-kit/notifications/gen/notifications/v1"
	"github.com/pwa-kit/notifications/internal/application"
	"github.com/pwa-kit/notifications/internal/domain"
)

type Server struct {
	notificationsv1.UnimplementedNotificationsServer
	service *application.Service
}

func New(service *application.Service) *Server { return &Server{service: service} }

func (s *Server) Publish(ctx context.Context, in *notificationsv1.PublishRequest) (*notificationsv1.PublishResponse, error) {
	if in == nil || in.Notification == nil {
		return nil, status.Error(codes.InvalidArgument, "notification is required")
	}
	req := domain.PublishRequest{Application: in.Application, MessageID: in.MessageId, Notification: notification(in.Notification), Delivery: delivery(in.Delivery)}
	switch target := in.Target.(type) {
	case *notificationsv1.PublishRequest_Topic:
		req.Target.Topic = target.Topic
	case *notificationsv1.PublishRequest_Broadcast:
		req.Target.Broadcast = target.Broadcast != nil
	default:
		return nil, status.Error(codes.InvalidArgument, "target is required")
	}
	result, err := s.service.Publish(ctx, req)
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return nil, status.FromContextError(err).Err()
		case errors.Is(err, application.ErrApplicationNotFound):
			return nil, status.Error(codes.NotFound, "application not found")
		case errors.Is(err, application.ErrApplicationDisabled):
			return nil, status.Error(codes.FailedPrecondition, "application disabled")
		case errors.Is(err, application.ErrInvalidArgument):
			return nil, status.Error(codes.InvalidArgument, "invalid publish request")
		case errors.Is(err, application.ErrPayloadTooLarge):
			return nil, status.Error(codes.ResourceExhausted, "payload too large")
		default:
			return nil, status.Error(codes.Internal, "publish failed")
		}
	}
	return &notificationsv1.PublishResponse{Matched: result.Matched, Accepted: result.Accepted, Removed: result.Removed, Failed: result.Failed}, nil
}

func notification(in *notificationsv1.Notification) domain.Notification {
	n := domain.Notification{Title: in.Title, Body: in.Body, URL: in.Url, Icon: in.Icon, Badge: in.Badge, Tag: in.Tag, Lang: in.Lang}
	for _, a := range in.Actions {
		n.Actions = append(n.Actions, domain.Action{ID: a.Id, Title: a.Title, URL: a.Url})
	}
	return n
}
func delivery(in *notificationsv1.DeliveryOptions) domain.DeliveryOptions {
	if in == nil {
		return domain.DeliveryOptions{TTL: 2419200, Urgency: domain.UrgencyNormal}
	}
	u := map[notificationsv1.Urgency]domain.Urgency{notificationsv1.Urgency_URGENCY_VERY_LOW: domain.UrgencyVeryLow, notificationsv1.Urgency_URGENCY_LOW: domain.UrgencyLow, notificationsv1.Urgency_URGENCY_NORMAL: domain.UrgencyNormal, notificationsv1.Urgency_URGENCY_HIGH: domain.UrgencyHigh}[in.Urgency]
	if u == "" && in.Urgency == notificationsv1.Urgency_URGENCY_UNSPECIFIED {
		u = domain.UrgencyNormal
	}
	return domain.DeliveryOptions{TTL: in.Ttl, Urgency: u, CollapseKey: in.CollapseKey}
}
