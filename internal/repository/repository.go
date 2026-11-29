package repository

import (
	"context"
	"time"

	"github.com/pwa-kit/notifications/internal/domain"
)

type Applications interface {
	Upsert(context.Context, domain.Application) (domain.Application, error)
	ByKey(context.Context, string) (domain.Application, error)
}

type Subscriptions interface {
	Upsert(context.Context, int64, domain.SubscriptionInput) (domain.Subscription, error)
	UpdateTopics(context.Context, int64, string, bool, []string) error
	Delete(context.Context, int64, string) error
	DeleteByID(context.Context, int64) error
	DeleteExpired(context.Context, int64, time.Time) (int64, error)
	ForTopic(context.Context, int64, string) ([]domain.Subscription, error)
	ForBroadcast(context.Context, int64) ([]domain.Subscription, error)
}
