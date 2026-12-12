package money

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestParseFormat(t *testing.T) {
	good := map[string]string{"50": "50.00", "50.5": "50.50", "1234.75": "1234.75", "0": "0.00", "0.07": "0.07", "007": "7.00"}
	for in, want := range good {
		n, err := Parse(in, 2)
		if err != nil {
			t.Fatalf("Parse(%q): %v", in, err)
		}
		if got := Format(n, 2); got != want {
			t.Errorf("Format(Parse(%q)) = %q, want %q", in, got, want)
		}
	}
	for _, in := range []string{"", "abc", "-1", "+1", "1e3", "NaN", "1.234", "1.", ".5", " ", "1,000"} {
		if _, err := Parse(in, 2); err == nil {
			t.Errorf("Parse(%q) accepted, want error", in)
		}
	}
	if _, err := Parse("12.5", 0); err == nil {
		t.Error("Parse with maxFrac 0 accepted a fraction")
	}
}

func TestCmp(t *testing.T) {
	p := func(s string) pgtype.Numeric { n, _ := Parse(s, 2); return n }
	cases := []struct {
		a, b string
		want int
	}{{"50", "50.00", 0}, {"49.99", "50", -1}, {"100", "99.5", 1}, {"0", "0.01", -1}, {"1000", "999.99", 1}}
	for _, c := range cases {
		if got := Cmp(p(c.a), p(c.b)); got != c.want {
			t.Errorf("Cmp(%s,%s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}
