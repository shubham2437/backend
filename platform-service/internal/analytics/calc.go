package analytics

import (
	"math"
	"strconv"

	"github.com/jackc/pgx/v5/pgtype"
)

func toFloat(n pgtype.Numeric) float64 {
	f, err := n.Float64Value()
	if err != nil || !f.Valid {
		return 0
	}
	return f.Float64
}

// percent is the change from prev to cur in percent, one decimal; nil when
// there is nothing to compare with (prev is zero).
func percent(cur, prev float64) *float64 {
	if prev == 0 {
		return nil
	}
	v := math.Round((cur-prev)/prev*1000) / 10
	return &v
}

// share is part as a percentage of whole, one decimal (0 when whole is 0).
func share(part, whole float64) float64 {
	if whole <= 0 {
		return 0
	}
	return math.Round(part/whole*1000) / 10
}

// trend compares a product's units with the previous period.
func trend(cur, prev int64) string {
	switch {
	case prev == 0:
		return "new"
	case float64(cur) > float64(prev)*1.05:
		return "up"
	case float64(cur) < float64(prev)*0.95:
		return "down"
	default:
		return "flat"
	}
}

// average is revenue / n as a 2-decimal string ("0.00" for n = 0).
func average(revenue pgtype.Numeric, n int32) string {
	if n <= 0 {
		return "0.00"
	}
	return strconv.FormatFloat(math.Round(toFloat(revenue)/float64(n)*100)/100, 'f', 2, 64)
}
