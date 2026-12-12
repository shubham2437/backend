package authkit

import "testing"

func TestFormatUUID_ParseUUID_RoundTrip(t *testing.T) {
	original := [16]byte{
		0x12, 0x34, 0x56, 0x78,
		0x9a, 0xbc,
		0xde, 0xf0,
		0x11, 0x22,
		0x33, 0x44, 0x55, 0x66, 0x77, 0x88,
	}
	s := FormatUUID(original)
	if len(s) != 36 {
		t.Fatalf("formatted length = %d, want 36", len(s))
	}

	parsed, err := ParseUUID(s)
	if err != nil {
		t.Fatalf("ParseUUID: %v", err)
	}
	if parsed != original {
		t.Fatalf("round-trip mismatch: got %v, want %v", parsed, original)
	}
}

func TestParseUUID_RejectsMalformed(t *testing.T) {
	bad := []string{"", "not-a-uuid", "12345678-1234-1234-1234", "zzzzzzzz-zzzz-zzzz-zzzz-zzzzzzzzzzzz"}
	for _, s := range bad {
		if _, err := ParseUUID(s); err == nil {
			t.Errorf("ParseUUID(%q) succeeded, want an error", s)
		}
	}
}
