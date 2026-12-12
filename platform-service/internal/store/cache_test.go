package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/localbizconnect/platform-service/internal/platform/cache"
	"github.com/localbizconnect/platform-service/internal/platform/db"
	"github.com/localbizconnect/platform-service/internal/platform/httpx"
	"github.com/localbizconnect/platform-service/internal/platform/money"
	"github.com/localbizconnect/platform-service/internal/platform/redistest"
	"github.com/localbizconnect/platform-service/internal/storecache"
)

// The seller's store lookup goes through JSON on its way into and out of Redis:
// every field RequireStore and the handlers read must come back identical.
func TestStoreSurvivesTheCache(t *testing.T) {
	client, _ := redistest.New(t)
	mc := storecache.New(cache.NewRedis(client))

	minOrder, _ := money.Parse("500.50", 2)
	want := db.SellerStore{
		ID:            pgtype.UUID{Bytes: [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, byte(time.Now().UnixNano())}, Valid: true},
		BusinessID:    pgtype.UUID{Bytes: [16]byte{9, 9, 9, byte(time.Now().UnixNano() >> 8)}, Valid: true},
		Name:          "ABC Store",
		Slug:          "abc-store",
		Tagline:       pgtype.Text{String: "Best prices", Valid: true},
		MinOrderValue: minOrder,
		AcceptsOrders: true,
		Status:        "draft",
		CreatedAt:     pgtype.Timestamptz{Time: time.Date(2026, 10, 9, 1, 2, 3, 0, time.UTC), Valid: true},
		UpdatedAt:     pgtype.Timestamptz{Time: time.Date(2026, 10, 9, 4, 5, 6, 0, time.UTC), Valid: true},
	}
	key := storecache.KeySellerStore(httpx.ID(want.BusinessID))
	t.Cleanup(func() { mc.Raw().Delete(context.Background(), key) })

	loads := 0
	load := func() (db.SellerStore, error) { loads++; return want, nil }
	for i := 0; i < 2; i++ {
		got, err := cache.Remember(context.Background(), mc.Raw(), key, storecache.StoreTTL, load)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != want.ID || got.BusinessID != want.BusinessID || got.Name != want.Name || got.Slug != want.Slug ||
			got.Tagline != want.Tagline || got.AcceptsOrders != want.AcceptsOrders || got.Status != want.Status ||
			money.Format(got.MinOrderValue, 2) != "500.50" || !got.CreatedAt.Time.Equal(want.CreatedAt.Time) || !got.UpdatedAt.Time.Equal(want.UpdatedAt.Time) {
			t.Fatalf("call %d came back different:\n got  %+v\n want %+v", i, got, want)
		}
	}
	if loads != 1 {
		t.Fatalf("loaded %d times, want 1", loads)
	}

	mc.StoreChanged(context.Background(), want.ID, want.BusinessID)
	if _, err := cache.Remember(context.Background(), mc.Raw(), key, storecache.StoreTTL, load); err != nil || loads != 2 {
		t.Fatalf("after StoreChanged the next read must go to the database: loads=%d err=%v", loads, err)
	}
}
