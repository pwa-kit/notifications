package sqlite

import (
	"context"

	"github.com/pwa-kit/notifications/internal/domain"
)

// SubscriptionStore adapts Store's application Upsert and subscription Upsert
// without overloading a method name in Go.
type SubscriptionStore struct{ *Store }

func (s SubscriptionStore) Upsert(ctx context.Context, applicationID int64, in domain.SubscriptionInput) (domain.Subscription, error) {
	return s.Store.UpsertSubscription(ctx, applicationID, in)
}
