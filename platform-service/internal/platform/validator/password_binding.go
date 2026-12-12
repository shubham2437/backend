package validator

import (
	"github.com/gin-gonic/gin/binding"
	playground "github.com/go-playground/validator/v10"
)

// PasswordTag is the struct-tag name for ValidatePassword, e.g.
// `binding:"required,password"`.
const PasswordTag = "password"

// Registered once at import so every ShouldBindJSON sees the tag.
func init() {
	if v, ok := binding.Validator.Engine().(*playground.Validate); ok {
		_ = v.RegisterValidation(PasswordTag, func(fl playground.FieldLevel) bool {
			return ValidatePassword(fl.Field().String())
		})
	}
}
