package authkit

import "testing"

func TestIsValidPhone(t *testing.T) {
	valid := []string{"+919999999999", "+14155552671", "+447911123456"}
	invalid := []string{"", "9999999999", "+0999999999", "not-a-phone", "+91999", "+919999999999999999"}

	for _, p := range valid {
		if !IsValidPhone(p) {
			t.Errorf("IsValidPhone(%q) = false, want true", p)
		}
	}
	for _, p := range invalid {
		if IsValidPhone(p) {
			t.Errorf("IsValidPhone(%q) = true, want false", p)
		}
	}
}

func TestNormalizeMobile(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"9876543210", "+919876543210", true},
		{"98765 43210", "+919876543210", true},
		{"98765-43210", "+919876543210", true},
		{"09876543210", "+919876543210", true},
		{"919876543210", "+919876543210", true},
		{"+91 98765 43210", "+919876543210", true},
		{"+14155552671", "+14155552671", true},
		{"  9876543210  ", "+919876543210", true},
		{"5876543210", "", false},  // Indian mobiles start 6-9
		{"987654321", "", false},   // too short
		{"98765432101", "", false}, // too long
		{"+0123456789", "", false},
		{"abcdefghij", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := NormalizeMobile(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("NormalizeMobile(%q) = (%q, %v), want (%q, %v)", c.in, got, ok, c.want, c.ok)
		}
	}
}
