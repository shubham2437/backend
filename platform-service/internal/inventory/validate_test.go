package inventory

import (
	"testing"
	"time"
)

const (
	v1 = "00000000-0000-0000-0000-000000000001"
	v2 = "00000000-0000-0000-0000-000000000002"
)

func TestParseItems(t *testing.T) {
	items, f := parseItems([]ReceiptItemInput{{VariantID: v1, Quantity: 5, UnitCost: "42.50"}, {VariantID: v2, Quantity: 1}})
	if f != nil {
		t.Fatalf("rejected: %s", f.msg)
	}
	if len(items) != 2 || !items[0].cost.Valid || items[1].cost.Valid {
		t.Errorf("unit cost handling wrong: %+v", items)
	}
	for name, in := range map[string][]ReceiptItemInput{
		"duplicate variant": {{VariantID: v1, Quantity: 1}, {VariantID: v1, Quantity: 2}},
		"bad id":            {{VariantID: "nope", Quantity: 1}},
		"negative cost":     {{VariantID: v1, Quantity: 1, UnitCost: "-1"}},
		"three decimals":    {{VariantID: v1, Quantity: 1, UnitCost: "1.234"}},
	} {
		if _, f := parseItems(in); f == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseReceivedOn(t *testing.T) {
	if d, f := parseReceivedOn(""); f != nil || !d.Valid {
		t.Errorf("default date: %v %v", d, f)
	}
	if d, f := parseReceivedOn("2026-01-15"); f != nil || d.Time.Format(dateLayout) != "2026-01-15" {
		t.Errorf("explicit date: %v %v", d, f)
	}
	future := time.Now().UTC().AddDate(0, 0, 10).Format(dateLayout)
	for _, bad := range []string{"15/01/2026", "2026-13-01", "yesterday", future} {
		if _, f := parseReceivedOn(bad); f == nil {
			t.Errorf("parseReceivedOn(%q) accepted", bad)
		}
	}
}

func TestCodes(t *testing.T) {
	for _, ok := range []string{"GDN-1", "WH-12", "A", "SHOP-MAIN-2"} {
		if !codePattern.MatchString(ok) {
			t.Errorf("%q rejected", ok)
		}
	}
	for _, bad := range []string{"gdn-1", "GDN 1", "", "THIS-CODE-IS-TOO-LONG-FOR-IT", "A_B"} {
		if codePattern.MatchString(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	if normCode(" gdn-1 ") != "GDN-1" {
		t.Error("normCode")
	}
}

func TestNewRefIsV4(t *testing.T) {
	a, b := newRef(), newRef()
	if !a.Valid || a == b {
		t.Fatal("newRef must be valid and random")
	}
	if a.Bytes[6]>>4 != 4 || a.Bytes[8]>>6 != 2 {
		t.Errorf("not a v4 uuid: % x", a.Bytes)
	}
}
