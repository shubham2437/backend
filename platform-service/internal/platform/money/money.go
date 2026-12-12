// Package money converts between the decimal strings the API speaks ("50.00")
// and Postgres NUMERIC (pgtype.Numeric). Money is never a float: the JSON
// carries strings and the database carries NUMERIC.
package money

import (
	"errors"
	"math/big"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
)

// ErrInvalid means the text is not a plain non-negative decimal within the
// allowed number of fraction digits.
var ErrInvalid = errors.New("money: invalid amount")

// Parse reads a plain decimal such as "50", "50.5" or "1234.75". It rejects
// negatives, exponents, NaN, and more than maxFrac fraction digits, so a value
// that would not round-trip through NUMERIC(_, maxFrac) is a clear 400 instead
// of a silent rounding.
func Parse(s string, maxFrac int) (pgtype.Numeric, error) {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
		return pgtype.Numeric{}, ErrInvalid
	}
	whole, frac, hasDot := strings.Cut(s, ".")
	if whole == "" || len(frac) > maxFrac || (hasDot && frac == "") || !digits(whole) || !digits(frac) {
		return pgtype.Numeric{}, ErrInvalid
	}
	var n pgtype.Numeric
	if err := n.Scan(s); err != nil {
		return pgtype.Numeric{}, ErrInvalid
	}
	return n, nil
}

func digits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Format renders n with exactly frac fraction digits ("50.00"); a NULL
// column renders as "".
func Format(n pgtype.Numeric, frac int) string {
	if !n.Valid || n.NaN || n.InfinityModifier != pgtype.Finite {
		return ""
	}
	// value = Int * 10^Exp
	v := new(big.Int).Set(n.Int)
	neg := v.Sign() < 0
	v.Abs(v)
	exp := int(n.Exp)
	for exp > 0 {
		v.Mul(v, big.NewInt(10))
		exp--
	}
	digitsStr := v.String()
	scale := -exp // fraction digits currently held in digitsStr
	if scale < 0 {
		scale = 0
	}
	if len(digitsStr) <= scale {
		digitsStr = strings.Repeat("0", scale-len(digitsStr)+1) + digitsStr
	}
	whole := digitsStr[:len(digitsStr)-scale]
	fracPart := digitsStr[len(digitsStr)-scale:]
	for len(fracPart) < frac {
		fracPart += "0"
	}
	fracPart = fracPart[:frac]
	out := whole
	if frac > 0 {
		out += "." + fracPart
	}
	if neg {
		out = "-" + out
	}
	return out
}

// Ptr is Format for an optional column: nil when the column is NULL.
func Ptr(n pgtype.Numeric, frac int) *string {
	if !n.Valid {
		return nil
	}
	s := Format(n, frac)
	return &s
}

// Cmp compares two valid, finite amounts: -1, 0 or +1.
func Cmp(a, b pgtype.Numeric) int { return rat(a).Cmp(rat(b)) }

func rat(n pgtype.Numeric) *big.Rat {
	r := new(big.Rat)
	if !n.Valid || n.NaN || n.Int == nil {
		return r
	}
	r.SetInt(n.Int)
	pow := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(abs(int(n.Exp)))), nil)
	if n.Exp > 0 {
		r.Mul(r, new(big.Rat).SetInt(pow))
	} else if n.Exp < 0 {
		r.Quo(r, new(big.Rat).SetInt(pow))
	}
	return r
}

func abs(i int) int {
	if i < 0 {
		return -i
	}
	return i
}
