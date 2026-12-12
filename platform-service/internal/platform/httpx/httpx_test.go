package httpx

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func ctxWithQuery(q string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/x?"+q, nil)
	return c, rec
}

func TestSlug(t *testing.T) {
	cases := map[string]string{
		"Sugar 1kg pack":         "sugar-1kg-pack",
		"  --Hello,   World!-- ": "hello-world",
		"ABC Store":              "abc-store",
		"!!!":                    "",
		"Ünïcode café":           "n-code-caf",
	}
	for in, want := range cases {
		if got := Slug(in, 60); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
	if got := Slug("aaaa-bbbb-cccc", 6); got != "aaaa-b" {
		t.Errorf("truncation: %q", got)
	}
	for _, s := range []string{"sugar-1kg-pack", "abc-store", "n-code-caf"} {
		if !SlugPattern.MatchString(s) {
			t.Errorf("generated slug %q fails the DB pattern", s)
		}
	}
}

func TestParsePage(t *testing.T) {
	c, _ := ctxWithQuery("")
	if p, ok := ParsePage(c); !ok || p.Limit != 20 || p.Offset != 0 {
		t.Errorf("defaults: %+v %v", p, ok)
	}
	c, _ = ctxWithQuery("limit=50&offset=100")
	if p, ok := ParsePage(c); !ok || p.Limit != 50 || p.Offset != 100 {
		t.Errorf("explicit: %+v %v", p, ok)
	}
	for _, q := range []string{"limit=0", "limit=101", "limit=x", "offset=-1", "offset=x"} {
		c, rec := ctxWithQuery(q)
		if _, ok := ParsePage(c); ok || rec.Code != http.StatusBadRequest {
			t.Errorf("%s: ok=%v code=%d", q, ok, rec.Code)
		}
	}
}

func TestTrim(t *testing.T) {
	p := Page{Limit: 2}
	rows, info := Trim(p, []int{1, 2, 3})
	if len(rows) != 2 || !info.HasMore {
		t.Errorf("over: %v %+v", rows, info)
	}
	rows, info = Trim(p, []int{1, 2})
	if len(rows) != 2 || info.HasMore {
		t.Errorf("exact: %v %+v", rows, info)
	}
	if p.Fetch() != 3 {
		t.Errorf("Fetch = %d", p.Fetch())
	}
}

func TestUUIDHelpers(t *testing.T) {
	id, ok := UUID("00000000-0000-0000-0000-0000000000ab")
	if !ok || ID(id) != "00000000-0000-0000-0000-0000000000ab" {
		t.Fatalf("round trip: %v %v", id, ok)
	}
	if _, ok := UUID("not-a-uuid"); ok {
		t.Error("garbage accepted")
	}
}
