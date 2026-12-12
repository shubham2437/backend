package apierror

import "testing"

// A registry key with no code mapping is a bug caught here, not discovered
// from a support ticket after RespondWithAPIError silently falls back to
// LBC5000InternalServer for it.
func TestErrorRegistryCompleteness(t *testing.T) {
	for key := range ErrorRegistry {
		if _, ok := ErrorKeyToCode[key]; !ok {
			t.Errorf("ErrorRegistry key %q has no ErrorKeyToCode entry", key)
		}
	}
}

// The inverse: an ErrorKeyToCode entry for a key that isn't actually in
// ErrorRegistry is dead weight nothing can ever trigger.
func TestErrorKeyToCodeHasNoOrphans(t *testing.T) {
	for key := range ErrorKeyToCode {
		if _, ok := ErrorRegistry[key]; !ok {
			t.Errorf("ErrorKeyToCode key %q has no ErrorRegistry entry", key)
		}
	}
}
