package domain

import "time"

type Application struct {
	ID              int64
	Key             string
	Name            string
	Origin          string
	Scope           string
	Enabled         bool
	VAPIDPublicKey  string
	VAPIDPrivateKey string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

type Subscription struct {
	ID             int64
	PublicID       string
	ApplicationID  int64
	Endpoint       string
	EndpointHash   []byte
	P256dh         string
	Auth           string
	ExpirationTime *time.Time
	AllTopics      bool
	Topics         []string
	LastSeenAt     time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

type SubscriptionInput struct {
	Endpoint       string
	P256dh         string
	Auth           string
	ExpirationTime *time.Time
	AllTopics      bool
	Topics         []string
}

type Notification struct {
	Title   string
	Body    string
	URL     string
	Icon    *string
	Badge   *string
	Tag     *string
	Lang    *string
	Actions []Action
}

type Action struct {
	ID    string
	Title string
	URL   string
}

type Urgency string

const (
	UrgencyVeryLow Urgency = "very-low"
	UrgencyLow     Urgency = "low"
	UrgencyNormal  Urgency = "normal"
	UrgencyHigh    Urgency = "high"
)

type DeliveryOptions struct {
	TTL         uint32
	Urgency     Urgency
	CollapseKey *string
}

type PublishTarget struct {
	Topic     string
	Broadcast bool
}

type PublishRequest struct {
	Application  string
	MessageID    string
	Target       PublishTarget
	Notification Notification
	Delivery     DeliveryOptions
}

type PublishResult struct {
	Matched  uint64
	Accepted uint64
	Removed  uint64
	Failed   uint64
}
