// Command chatsync re-sends every seller-buyer connection to the chat service.
// Use it once after chat_db is first created (or reset), and any time a live
// push was lost because chat was down. It is safe to run repeatedly: chat
// applies each state idempotently.
//
//	DATABASE_URL=<main_db url> CHAT_INTERNAL_URL=http://localhost:10083 INTERNAL_API_TOKEN=... go run ./cmd/chatsync
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/localbizconnect/platform-service/internal/chatsync"
	"github.com/localbizconnect/platform-service/internal/platform/config"
	"github.com/localbizconnect/platform-service/internal/platform/db"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "chatsync:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.LoadWorker()
	if err != nil {
		return err
	}
	client := chatsync.New(cfg.ChatInternalURL, cfg.InternalToken, nil)
	if client == nil {
		return fmt.Errorf("CHAT_INTERNAL_URL and INTERNAL_API_TOKEN are required")
	}
	ctx := context.Background()
	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	rows, err := db.NewStore(pool).ListBindingsForSync(ctx)
	if err != nil {
		return err
	}
	failed := 0
	for _, r := range rows {
		s := chatsync.FromRow(r.ID.Bytes, r.SellerID.Bytes, r.BuyerID.Bytes, r.SellerUserID.Bytes, r.BuyerUserID.Bytes, r.Status, r.UpdatedAt.Time)
		if err := client.Send(ctx, s); err != nil {
			failed++
			fmt.Fprintf(os.Stderr, "binding %s: %v\n", s.BindingID, err)
		}
	}
	fmt.Printf("synced %d of %d connections\n", len(rows)-failed, len(rows))
	if failed > 0 {
		return fmt.Errorf("%d failed", failed)
	}
	return nil
}
