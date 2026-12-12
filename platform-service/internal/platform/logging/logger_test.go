package logging

import "testing"

func TestNew_ValidLevelsParse(t *testing.T) {
	for _, level := range []string{"", "debug", "info", "warn", "error"} {
		if _, err := New(level); err != nil {
			t.Errorf("New(%q): %v", level, err)
		}
	}
}

func TestNew_InvalidLevelErrors(t *testing.T) {
	if _, err := New("not-a-level"); err == nil {
		t.Fatal("expected an error for an invalid LOG_LEVEL, got nil")
	}
}
