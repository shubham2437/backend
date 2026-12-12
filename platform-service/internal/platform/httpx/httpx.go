// Package httpx holds the small request helpers the seller-side modules
// (store, catalog, inventory) share: UUID path params, pagination, and
// mapping Postgres errors to API errors.
package httpx

import (
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/authkit"
)

// UUID parses a textual UUID. ok is false for anything malformed.
func UUID(s string) (pgtype.UUID, bool) {
	b, err := authkit.ParseUUID(s)
	if err != nil {
		return pgtype.UUID{}, false
	}
	return pgtype.UUID{Bytes: b, Valid: true}, true
}

// ID renders a pgtype.UUID for a response; "" for NULL.
func ID(u pgtype.UUID) string {
	if !u.Valid {
		return ""
	}
	return authkit.FormatUUID(u.Bytes)
}

// OptID is ID for an optional column: nil when NULL.
func OptID(u pgtype.UUID) *string {
	if !u.Valid {
		return nil
	}
	s := ID(u)
	return &s
}

// PathUUID reads the named path parameter as a UUID. A malformed id answers
// 404, the same as an id that does not exist, so ids cannot be probed.
func PathUUID(c *gin.Context, name string) (pgtype.UUID, bool) {
	id, ok := UUID(c.Param(name))
	if !ok {
		apierror.RespondWithAPIError(c, "ErrNotFound")
		return pgtype.UUID{}, false
	}
	return id, true
}

// QueryUUID reads an optional UUID query parameter. present is false when the
// parameter is absent; ok is false (after answering 400) when it is malformed.
func QueryUUID(c *gin.Context, name string) (id pgtype.UUID, present, ok bool) {
	raw := c.Query(name)
	if raw == "" {
		return pgtype.UUID{}, false, true
	}
	id, valid := UUID(raw)
	if !valid {
		apierror.RespondWithAPIError(c, "ErrInvalidInput", name+" is not a valid id")
		return pgtype.UUID{}, false, false
	}
	return id, true, true
}

// Page is a limit/offset window. Handlers fetch Limit+1 rows to learn whether
// another page exists (see Trim).
type Page struct {
	Limit  int32
	Offset int32
}

const (
	defaultLimit = 20
	maxLimit     = 100
)

// ParsePage reads ?limit= and ?offset=. A bad value answers 400.
func ParsePage(c *gin.Context) (Page, bool) {
	p := Page{Limit: defaultLimit}
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxLimit {
			apierror.RespondWithAPIError(c, "ErrInvalidInput", "limit must be between 1 and 100")
			return p, false
		}
		p.Limit = int32(n)
	}
	if raw := c.Query("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > 1_000_000 {
			apierror.RespondWithAPIError(c, "ErrInvalidInput", "offset must be a non-negative number")
			return p, false
		}
		p.Offset = int32(n)
	}
	return p, true
}

// Fetch is the LIMIT to pass to the query: one more than the page size.
func (p Page) Fetch() int32 { return p.Limit + 1 }

// PageInfo is the pagination block returned beside a list.
type PageInfo struct {
	Limit   int32 `json:"limit"`
	Offset  int32 `json:"offset"`
	HasMore bool  `json:"has_more"`
}

// Trim cuts rows fetched with Fetch() to the page size and reports HasMore.
func Trim[T any](p Page, rows []T) ([]T, PageInfo) {
	info := PageInfo{Limit: p.Limit, Offset: p.Offset}
	if int32(len(rows)) > p.Limit {
		info.HasMore = true
		rows = rows[:p.Limit]
	}
	return rows, info
}

// PGError returns the Postgres error inside err, if any.
func PGError(err error) (*pgconn.PgError, bool) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr, true
	}
	return nil, false
}

// UniqueViolation returns the violated constraint/index name for a 23505.
func UniqueViolation(err error) (string, bool) {
	if pgErr, ok := PGError(err); ok && pgErr.Code == "23505" {
		return pgErr.ConstraintName, true
	}
	return "", false
}

// IsCheckViolation reports a 23514, i.e. a CHECK the Go validation missed.
func IsCheckViolation(err error) bool {
	pgErr, ok := PGError(err)
	return ok && pgErr.Code == "23514"
}

// IsForeignKeyViolation reports a 23503.
func IsForeignKeyViolation(err error) bool {
	pgErr, ok := PGError(err)
	return ok && pgErr.Code == "23503"
}
