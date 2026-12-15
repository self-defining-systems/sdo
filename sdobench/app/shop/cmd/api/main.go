// Command api serves the shop HTTP API.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/self-defining-systems/sdo/sdobench/app/shop/internal/shop"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	dbTimeout := shop.EnvDuration("DB_TIMEOUT", 2*time.Second)
	db, err := shop.Open(ctx, shop.Env("DATABASE_URL", "postgres://shop:shop@localhost:5432/shop"),
		shop.EnvInt("DB_POOL_SIZE", 10), dbTimeout)
	if err != nil {
		log.Fatal(err)
	}
	// Retry the migration until Postgres is up; the process stays alive but not ready meanwhile.
	go func() {
		for ctx.Err() == nil {
			if err := db.Migrate(ctx); err == nil {
				return
			} else {
				log.Printf("migrate: %v", err)
			}
			time.Sleep(2 * time.Second)
		}
	}()

	rt := shop.EnvDuration("REDIS_TIMEOUT", 200*time.Millisecond)
	cache := &shop.Redis{
		Client:  redis.NewClient(&redis.Options{Addr: shop.Env("REDIS_ADDR", "localhost:6379"), DialTimeout: rt, ReadTimeout: rt, WriteTimeout: rt, MaxRetries: -1}),
		Timeout: rt,
		TTL:     shop.EnvDuration("CACHE_TTL", 60*time.Second),
	}
	srv := &http.Server{
		Addr:              ":" + shop.Env("PORT", "8080"),
		Handler:           (&shop.Server{Store: db, Cache: cache}).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	log.Printf("api listening on %s", srv.Addr)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
