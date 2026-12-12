package validator

import "regexp"

var phoneRegex = regexp.MustCompile(`^\+[1-9]\d{1,14}$`)

func ValidatePhone(phone string) bool {
	return phoneRegex.MatchString(phone)
}
