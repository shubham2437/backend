package httpx

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/platform/apierror"
)

// BindJSON decodes the body into dst and runs its `binding` tags. On failure
// it answers 400 with one detail per bad field and returns false.
func BindJSON(c *gin.Context, dst any) bool {
	err := c.ShouldBindJSON(dst)
	if err == nil {
		return true
	}
	var verrs validator.ValidationErrors
	if errors.As(err, &verrs) {
		details := make([]apierror.ValidationErrorDetail, 0, len(verrs))
		for _, fe := range verrs {
			details = append(details, apierror.ValidationErrorDetail{Field: snake(fe.Field()), Issue: issue(fe)})
		}
		apierror.RespondWithErrorEnvelope(c, 400, "InvalidInput", apierror.LBC4000InvalidInput, "Invalid request", details...)
		return false
	}
	apierror.RespondWithAPIError(c, "ErrInvalidInput", "request body is not valid JSON of the expected shape")
	return false
}

func issue(fe validator.FieldError) string {
	switch fe.Tag() {
	case "required":
		return "is required"
	case "min":
		if fe.Kind().String() == "string" {
			return fmt.Sprintf("must be at least %s characters", fe.Param())
		}
		return fmt.Sprintf("must be at least %s", fe.Param())
	case "max":
		if fe.Kind().String() == "string" {
			return fmt.Sprintf("must be at most %s characters", fe.Param())
		}
		return fmt.Sprintf("must be at most %s", fe.Param())
	case "oneof":
		return "must be one of: " + strings.ReplaceAll(fe.Param(), " ", ", ")
	case "uuid":
		return "must be a valid id"
	default:
		return "is invalid"
	}
}

// snake turns a Go field name (MinOrderValue) into its JSON spelling.
func snake(s string) string {
	var b strings.Builder
	for i, r := range s {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('_')
			}
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Invalid answers 400 with one field-level detail; the common "this single
// value is wrong" case after the shape has been bound.
func Invalid(c *gin.Context, field, issue string) {
	apierror.RespondWithErrorEnvelope(c, 400, "InvalidInput", apierror.LBC4000InvalidInput, "Invalid request",
		apierror.ValidationErrorDetail{Field: field, Issue: issue})
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// SlugPattern is the CHECK on store and product slugs.
var SlugPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// Slug lower-cases s and joins its letters and digits with single hyphens,
// capped at max characters. Returns "" when nothing usable is left.
func Slug(s string, max int) string {
	s = nonSlug.ReplaceAllString(strings.ToLower(s), "-")
	s = strings.Trim(s, "-")
	if len(s) > max {
		s = strings.Trim(s[:max], "-")
	}
	return s
}

// Time renders a timestamp for a response in UTC RFC 3339; "" for NULL.
func Time(t pgtype.Timestamptz) string {
	if !t.Valid {
		return ""
	}
	return t.Time.UTC().Format(time.RFC3339)
}

// OptTime is Time for an optional column: nil when NULL.
func OptTime(t pgtype.Timestamptz) *string {
	if !t.Valid {
		return nil
	}
	s := Time(t)
	return &s
}

// Text / OptText convert between optional JSON strings and nullable columns.
func Text(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	return &t.String
}

// NullText is "" -> NULL, anything else -> the trimmed value.
func NullText(s string) pgtype.Text {
	s = strings.TrimSpace(s)
	return pgtype.Text{String: s, Valid: s != ""}
}
