package shop

import (
	"context"
	"encoding/json"
	"time"

	"github.com/redis/go-redis/v9"
)

// Cache is a best-effort order cache. Errors mean "treat as a miss".
type Cache interface {
	Get(ctx context.Context, id string) (Order, bool, error)
	Set(ctx context.Context, o Order) error
}

// Redis caches orders with a per-call timeout.
type Redis struct {
	Client  *redis.Client
	Timeout time.Duration
	TTL     time.Duration
}

func key(id string) string { return "order:" + id }

func (r *Redis) Get(ctx context.Context, id string) (Order, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()
	b, err := r.Client.Get(ctx, key(id)).Bytes()
	if err == redis.Nil {
		return Order{}, false, nil
	}
	if err != nil {
		return Order{}, false, err
	}
	var o Order
	if err := json.Unmarshal(b, &o); err != nil {
		return Order{}, false, err
	}
	return o, true, nil
}

func (r *Redis) Set(ctx context.Context, o Order) error {
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()
	return r.Client.Set(ctx, key(o.ID), b, r.TTL).Err()
}
