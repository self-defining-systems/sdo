// Command worker ships new orders.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/app/shop/internal/shop"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	db, err := shop.Open(ctx, shop.Env("DATABASE_URL", "postgres://shop:shop@localhost:5432/shop"),
		shop.EnvInt("DB_POOL_SIZE", 2), shop.EnvDuration("DB_TIMEOUT", 2*time.Second))
	if err != nil {
		log.Fatal(err)
	}
	batch := shop.EnvInt("BATCH_SIZE", 10)
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	log.Print("worker started")
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			n, err := db.ShipNew(ctx, batch)
			if err != nil {
				log.Printf("ship: %v", err)
			} else if n > 0 {
				log.Printf("shipped %d orders", n)
			}
		}
	}
}
