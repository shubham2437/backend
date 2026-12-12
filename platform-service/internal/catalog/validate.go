package catalog

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/platform/apierror"
	"github.com/localbizconnect/platform-service/internal/platform/httpx"
	"github.com/localbizconnect/platform-service/internal/platform/money"
)

// failure is a business-rule rejection found inside a transaction. The closure
// returns nil (so nothing is half-written) and the handler answers it after.
type failure struct {
	key   string // apierror.ErrorRegistry key
	msg   string
	field string // set for a 400 that names one input field
}

func (f *failure) respond(c *gin.Context) {
	if f.field != "" {
		httpx.Invalid(c, f.field, f.msg)
		return
	}
	apierror.RespondWithAPIError(c, f.key, f.msg)
}

func invalid(field, msg string) *failure {
	return &failure{key: "ErrInvalidInput", field: field, msg: msg}
}
func conflict(msg string) *failure { return &failure{key: "ErrConflict", msg: msg} }
func notFound(msg string) *failure { return &failure{key: "ErrNotFound", msg: msg} }

var (
	hsnPattern = regexp.MustCompile(`^[0-9]{4,8}$`)
	skuPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/ \-]{0,63}$`)
	gstRates   = map[string]bool{"0.00": true, "0.25": true, "3.00": true, "5.00": true, "12.00": true, "18.00": true, "28.00": true}
)

// parseGST reads "" as "no GST rate set".
func parseGST(s string) (pgtype.Numeric, *failure) {
	if strings.TrimSpace(s) == "" {
		return pgtype.Numeric{}, nil
	}
	n, err := money.Parse(s, 2)
	if err != nil || !gstRates[money.Format(n, 2)] {
		return pgtype.Numeric{}, invalid("gst_rate", "must be one of 0, 0.25, 3, 5, 12, 18, 28")
	}
	return n, nil
}

func parseHSN(s string) (pgtype.Text, *failure) {
	s = strings.TrimSpace(s)
	if s != "" && !hsnPattern.MatchString(s) {
		return pgtype.Text{}, invalid("hsn_code", "must be 4 to 8 digits")
	}
	return httpx.NullText(s), nil
}

type parsedTier struct {
	minQty int32
	price  pgtype.Numeric
}

// parsedVariant is a VariantInput after validation.
type parsedVariant struct {
	sku        string
	options    []byte
	mrp        pgtype.Numeric
	base       pgtype.Numeric
	trackStock bool
	tiers      []parsedTier
}

func parseOptions(m map[string]string) ([]byte, *failure) {
	if len(m) == 0 {
		return []byte("{}"), nil
	}
	for k, v := range m {
		if k = strings.TrimSpace(k); k == "" || len(k) > 40 || len(v) > 100 {
			return nil, invalid("options", "keys must be 1-40 characters and values at most 100")
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, invalid("options", "must be an object of text values")
	}
	return b, nil
}

func parseSKU(s string) (string, *failure) {
	s = strings.TrimSpace(s)
	if s != "" && !skuPattern.MatchString(s) {
		return "", invalid("sku", "use letters, digits and . _ / - (up to 64 characters)")
	}
	return s, nil
}

// parsePrices checks base_price and mrp together: both non-negative with at
// most 2 decimals, and base_price may not exceed mrp (a table CHECK).
func parsePrices(base, mrp string) (b, m pgtype.Numeric, f *failure) {
	b, err := money.Parse(base, 2)
	if err != nil {
		return b, m, invalid("base_price", "must be a non-negative amount with at most 2 decimals")
	}
	if strings.TrimSpace(mrp) != "" {
		if m, err = money.Parse(mrp, 2); err != nil {
			return b, m, invalid("mrp", "must be a non-negative amount with at most 2 decimals")
		}
		if money.Cmp(b, m) > 0 {
			return b, m, invalid("base_price", "cannot be higher than mrp")
		}
	}
	return b, m, nil
}

// parseTiers validates bulk prices against the variant's base price: min_qty
// values are unique, and the price never rises as the quantity grows.
func parseTiers(in []TierInput, base pgtype.Numeric) ([]parsedTier, *failure) {
	out := make([]parsedTier, 0, len(in))
	seen := map[int32]bool{}
	for _, t := range in {
		if seen[t.MinQty] {
			return nil, invalid("price_tiers", "min_qty values must be unique")
		}
		seen[t.MinQty] = true
		p, err := money.Parse(t.Price, 2)
		if err != nil {
			return nil, invalid("price_tiers", "each price must be a non-negative amount with at most 2 decimals")
		}
		out = append(out, parsedTier{minQty: t.MinQty, price: p})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].minQty < out[j].minQty })
	prev := base
	for _, t := range out {
		if money.Cmp(t.price, prev) > 0 {
			return nil, invalid("price_tiers", "a tier price cannot be higher than the base price or a lower tier's price")
		}
		prev = t.price
	}
	return out, nil
}

func parseVariant(in VariantInput) (parsedVariant, *failure) {
	var pv parsedVariant
	var f *failure
	if pv.sku, f = parseSKU(in.SKU); f != nil {
		return pv, f
	}
	if pv.options, f = parseOptions(in.Options); f != nil {
		return pv, f
	}
	if pv.base, pv.mrp, f = parsePrices(in.BasePrice, in.MRP); f != nil {
		return pv, f
	}
	if pv.tiers, f = parseTiers(in.PriceTiers, pv.base); f != nil {
		return pv, f
	}
	pv.trackStock = in.TrackStock == nil || *in.TrackStock
	return pv, nil
}

func parseAttributes(in []AttributeInput) ([]AttributeInput, *failure) {
	seen := map[string]bool{}
	out := make([]AttributeInput, 0, len(in))
	for _, a := range in {
		a.Key, a.Value = strings.TrimSpace(a.Key), strings.TrimSpace(a.Value)
		if a.Key == "" || a.Value == "" {
			return nil, invalid("attributes", "key and value cannot be blank")
		}
		if seen[a.Key] {
			return nil, invalid("attributes", "duplicate key: "+a.Key)
		}
		seen[a.Key] = true
		out = append(out, a)
	}
	return out, nil
}
