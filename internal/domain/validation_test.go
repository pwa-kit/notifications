package domain

import "testing"

func TestTopicValidation(t *testing.T) {
	valid := []string{"a", "alerts", "deployments.prod_1", "x-y"}
	invalid := []string{"", "A", "white space", ".prefix", string(make([]byte, 129))}
	for _, topic := range valid {
		if !ValidTopic(topic) {
			t.Errorf("expected valid: %q", topic)
		}
	}
	for _, topic := range invalid {
		if ValidTopic(topic) {
			t.Errorf("expected invalid: %q", topic)
		}
	}
}
