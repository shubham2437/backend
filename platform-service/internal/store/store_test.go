package store

import "testing"

func TestAllowedTransition(t *testing.T) {
	ok := [][2]string{
		{"draft", "active"}, {"draft", "closed"}, {"active", "paused"}, {"active", "closed"},
		{"paused", "active"}, {"paused", "closed"}, {"draft", "draft"}, {"closed", "closed"},
	}
	for _, c := range ok {
		if !allowedTransition(c[0], c[1]) {
			t.Errorf("%s -> %s should be allowed", c[0], c[1])
		}
	}
	bad := [][2]string{
		{"draft", "paused"}, {"active", "draft"}, {"paused", "draft"}, {"closed", "active"}, {"closed", "draft"}, {"closed", "paused"},
	}
	for _, c := range bad {
		if allowedTransition(c[0], c[1]) {
			t.Errorf("%s -> %s should be refused", c[0], c[1])
		}
	}
}
