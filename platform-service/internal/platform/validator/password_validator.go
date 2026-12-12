package validator

import (
	"unicode"
	"unicode/utf8"
)

const (
	passwordMinLen = 8
	// passwordMaxBytes mirrors authkit.MaxPasswordBytes (bcrypt's limit).
	// Counted in bytes, not characters, since UTF-8 can be multi-byte.
	passwordMaxBytes = 72
)

// ValidatePassword reports whether password is 8+ characters, at most 72
// bytes, and contains an uppercase letter, lowercase letter, digit, and
// special character.
func ValidatePassword(password string) bool {
	if len(password) > passwordMaxBytes || utf8.RuneCountInString(password) < passwordMinLen {
		return false
	}
	var upper, lower, number, special bool
	for _, r := range password {
		switch {
		case unicode.IsUpper(r):
			upper = true
		case unicode.IsLower(r):
			lower = true
		case unicode.IsDigit(r):
			number = true
		case unicode.IsPunct(r) || unicode.IsSymbol(r):
			special = true
		}
	}
	return upper && lower && number && special
}
