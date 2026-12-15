package shop

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Order is the API representation of an order.
type Order struct {
	ID     string `json:"id"`
	Item   string `json:"item"`
	Qty    int    `json:"qty"`
	Status string `json:"status"`
}

// ErrNotFound is returned when an order does not exist.
var ErrNotFound = errors.New("order not found")

// Store is the durable order storage.
type Store interface {
	Ping(ctx context.Context) error
	Insert(ctx context.Context, o Order) error
	Get(ctx context.Context, id string) (Order, error)
}

// PG is a Postgres-backed Store. Every call is bounded by Timeout.
type PG struct {
	Pool    *pgxpool.Pool
	Timeout time.Duration
}

const schema = `CREATE TABLE IF NOT EXISTS orders (
	id TEXT PRIMARY KEY,
	item TEXT NOT NULL,
	qty INT NOT NULL,
	status TEXT NOT NULL DEFAULT 'new',
	created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS orders_status_created ON orders (status, created_at)`

// Open connects a pool of the given size.
func Open(ctx context.Context, url string, poolSize int, timeout time.Duration) (*PG, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	cfg.MaxConns = int32(poolSize)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &PG{Pool: pool, Timeout: timeout}, nil
}

func (p *PG) ctx(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, p.Timeout)
}

// Migrate creates the schema if missing. Concurrent replicas are serialized with an advisory lock.
func (p *PG) Migrate(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*p.Timeout)
	defer cancel()
	tx, err := p.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(4242)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, schema); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (p *PG) Ping(ctx context.Context) error {
	ctx, cancel := p.ctx(ctx)
	defer cancel()
	// Ready means reachable and migrated, so the first request after startup cannot hit a missing table.
	var ok bool
	if err := p.Pool.QueryRow(ctx, `SELECT to_regclass('orders') IS NOT NULL`).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return errors.New("schema not migrated yet")
	}
	return nil
}

func (p *PG) Insert(ctx context.Context, o Order) error {
	ctx, cancel := p.ctx(ctx)
	defer cancel()
	_, err := p.Pool.Exec(ctx, `INSERT INTO orders (id, item, qty, status) VALUES ($1,$2,$3,$4)`,
		o.ID, o.Item, o.Qty, o.Status)
	return err
}

func (p *PG) Get(ctx context.Context, id string) (Order, error) {
	ctx, cancel := p.ctx(ctx)
	defer cancel()
	var o Order
	err := p.Pool.QueryRow(ctx, `SELECT id, item, qty, status FROM orders WHERE id=$1`, id).
		Scan(&o.ID, &o.Item, &o.Qty, &o.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return Order{}, ErrNotFound
	}
	return o, err
}

// ShipNew marks up to limit of the oldest new orders as shipped and returns how many changed.
func (p *PG) ShipNew(ctx context.Context, limit int) (int, error) {
	ctx, cancel := p.ctx(ctx)
	defer cancel()
	tag, err := p.Pool.Exec(ctx, `UPDATE orders SET status='shipped'
		WHERE status='new' AND id IN (
			SELECT id FROM orders WHERE status='new' ORDER BY created_at LIMIT $1 FOR UPDATE SKIP LOCKED)`, limit)
	return int(tag.RowsAffected()), err
}
