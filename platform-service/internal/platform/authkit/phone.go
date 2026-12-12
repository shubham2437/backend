package authkit

import (
	"regexp"
	"strings"
)

// Same pattern as the users.phone CHECK constraint in the migration — kept
// in sync deliberately, so a bad number is rejected by the API before it
// ever reaches Postgres.
var phonePattern = regexp.MustCompile(`^\+[1-9][0-9]{7,14}$`)

func IsValidPhone(phone string) bool {
	return phonePattern.MatchString(phone)
}

var (
	indianMobilePattern = regexp.MustCompile(`^[6-9][0-9]{9}$`)
	phoneSeparators     = strings.NewReplacer(" ", "", "-", "", "(", "", ")", "", ".", "")
)

// NormalizeMobile turns what a person types into the E.164 form users.phone
// stores. It accepts a 10-digit Indian mobile ("98765 43210", with or
// without a leading 0 or 91) and any valid international "+<number>"; it
// reports false for anything else rather than guessing.
func NormalizeMobile(input string) (string, bool) {
	s := phoneSeparators.Replace(strings.TrimSpace(input))
	switch {
	case strings.HasPrefix(s, "+"):
		if IsValidPhone(s) {
			return s, true
		}
		return "", false
	case indianMobilePattern.MatchString(s):
		return "+91" + s, true
	case len(s) == 11 && s[0] == '0' && indianMobilePattern.MatchString(s[1:]):
		return "+91" + s[1:], true
	case len(s) == 12 && strings.HasPrefix(s, "91") && indianMobilePattern.MatchString(s[2:]):
		return "+" + s, true
	}
	return "", false
}
