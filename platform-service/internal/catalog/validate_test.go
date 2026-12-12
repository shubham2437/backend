package catalog

import (
	"testing"

	"github.com/localbizconnect/platform-service/internal/platform/money"
)

func TestParseGST(t *testing.T) {
	for _, ok := range []string{"", "0", "0.25", "3", "5", "12", "18", "28", "18.00"} {
		if _, f := parseGST(ok); f != nil {
			t.Errorf("parseGST(%q) rejected: %s", ok, f.msg)
		}
	}
	for _, bad := range []string{"7", "-5", "abc", "18.5", "28.01"} {
		if _, f := parseGST(bad); f == nil {
			t.Errorf("parseGST(%q) accepted", bad)
		}
	}
}

func TestParseHSN(t *testing.T) {
	for _, ok := range []string{"", "1701", "17011490", " 1701 "} {
		if _, f := parseHSN(ok); f != nil {
			t.Errorf("parseHSN(%q) rejected", ok)
		}
	}
	for _, bad := range []string{"170", "170114901", "17O1", "ab"} {
		if _, f := parseHSN(bad); f == nil {
			t.Errorf("parseHSN(%q) accepted", bad)
		}
	}
}

func TestParsePrices(t *testing.T) {
	if _, _, f := parsePrices("50", "55"); f != nil {
		t.Errorf("50/55 rejected: %s", f.msg)
	}
	if _, _, f := parsePrices("50", "50.00"); f != nil {
		t.Errorf("base == mrp rejected")
	}
	if _, _, f := parsePrices("50", ""); f != nil {
		t.Errorf("no mrp rejected")
	}
	for _, c := range [][2]string{{"60", "55"}, {"abc", ""}, {"-1", ""}, {"50.123", ""}, {"50", "x"}, {"", ""}} {
		if _, _, f := parsePrices(c[0], c[1]); f == nil {
			t.Errorf("parsePrices(%q,%q) accepted", c[0], c[1])
		}
	}
}

func TestParseTiers(t *testing.T) {
	base, _ := money.Parse("50", 2)
	good := []TierInput{{MinQty: 200, Price: "42.50"}, {MinQty: 50, Price: "46"}} // out of order on purpose
	got, f := parseTiers(good, base)
	if f != nil {
		t.Fatalf("good tiers rejected: %s", f.msg)
	}
	if got[0].minQty != 50 || got[1].minQty != 200 {
		t.Errorf("tiers not sorted by min_qty: %+v", got)
	}
	bad := map[string][]TierInput{
		"price above base":          {{MinQty: 10, Price: "51"}},
		"price rises with quantity": {{MinQty: 10, Price: "40"}, {MinQty: 20, Price: "45"}},
		"duplicate min_qty":         {{MinQty: 10, Price: "40"}, {MinQty: 10, Price: "39"}},
		"bad price":                 {{MinQty: 10, Price: "cheap"}},
	}
	for name, in := range bad {
		if _, f := parseTiers(in, base); f == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if out, f := parseTiers(nil, base); f != nil || len(out) != 0 {
		t.Errorf("empty tiers: %v %v", out, f)
	}
}

func TestParseVariant(t *testing.T) {
	pv, f := parseVariant(VariantInput{SKU: " SUG-1KG ", BasePrice: "50", MRP: "55", Options: map[string]string{"size": "1kg"}})
	if f != nil {
		t.Fatalf("rejected: %s", f.msg)
	}
	if pv.sku != "SUG-1KG" || !pv.trackStock || string(pv.options) != `{"size":"1kg"}` {
		t.Errorf("parsed wrong: %+v", pv)
	}
	off := false
	if pv, _ := parseVariant(VariantInput{BasePrice: "1", TrackStock: &off}); pv.trackStock {
		t.Error("track_stock=false ignored")
	}
	for name, in := range map[string]VariantInput{
		"bad sku":     {SKU: "-bad", BasePrice: "1"},
		"empty price": {},
		"long option": {BasePrice: "1", Options: map[string]string{"k": string(make([]byte, 101))}},
	} {
		if _, f := parseVariant(in); f == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseAttributes(t *testing.T) {
	if _, f := parseAttributes([]AttributeInput{{Key: "Pack", Value: "1 kg"}, {Key: "Origin", Value: "India"}}); f != nil {
		t.Errorf("good attributes rejected: %s", f.msg)
	}
	if _, f := parseAttributes([]AttributeInput{{Key: "Pack", Value: "a"}, {Key: "Pack", Value: "b"}}); f == nil {
		t.Error("duplicate key accepted")
	}
	if _, f := parseAttributes([]AttributeInput{{Key: " ", Value: "a"}}); f == nil {
		t.Error("blank key accepted")
	}
}
