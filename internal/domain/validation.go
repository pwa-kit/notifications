package domain

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
)

var topicPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
var applicationKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
var collapseKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

func ValidTopic(topic string) bool        { return topicPattern.MatchString(topic) }
func ValidApplicationKey(key string) bool { return applicationKeyPattern.MatchString(key) }
func ValidCollapseKey(key string) bool    { return collapseKeyPattern.MatchString(key) }

func ValidateTopics(topics []string) error {
	seen := make(map[string]struct{}, len(topics))
	for _, topic := range topics {
		if !ValidTopic(topic) {
			return errors.New("invalid topic")
		}
		if _, ok := seen[topic]; ok {
			return errors.New("duplicate topic")
		}
		seen[topic] = struct{}{}
	}
	return nil
}

func ValidateNotification(n Notification) error {
	if strings.TrimSpace(n.Title) == "" || len(n.Title) > 256 {
		return errors.New("title is required and must not exceed 256 bytes")
	}
	if len(n.Body) > 4096 {
		return errors.New("body is too long")
	}
	if err := validatePublicURL(n.URL, false); err != nil {
		return errors.New("invalid default URL")
	}
	if len(n.Actions) > 8 {
		return errors.New("too many actions")
	}
	ids := map[string]struct{}{}
	for _, a := range n.Actions {
		if a.ID == "" || len(a.ID) > 64 || a.Title == "" || len(a.Title) > 128 {
			return errors.New("invalid action")
		}
		if _, exists := ids[a.ID]; exists {
			return errors.New("duplicate action ID")
		}
		ids[a.ID] = struct{}{}
		if err := validatePublicURL(a.URL, false); err != nil {
			return errors.New("invalid action URL")
		}
	}
	return nil
}

func validatePublicURL(raw string, requireHTTPS bool) error {
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.User != nil || u.Host == "" {
		return errors.New("invalid URL")
	}
	if requireHTTPS && u.Scheme != "https" {
		return errors.New("HTTPS required")
	}
	if !requireHTTPS && u.Scheme != "https" && u.Scheme != "http" {
		return errors.New("HTTP(S) required")
	}
	return nil
}

func ValidatePushEndpoint(raw string) error { return validatePublicURL(raw, true) }
