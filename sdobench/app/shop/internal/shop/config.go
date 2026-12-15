// Package shop holds the order store, cache and HTTP handlers shared by the binaries.
package shop

import (
	"os"
	"strconv"
	"time"
)

// Env returns the environment variable key or def when unset or empty.
func Env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// EnvInt parses an integer environment variable, falling back to def.
func EnvInt(key string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(key)); err == nil && n > 0 {
		return n
	}
	return def
}

// EnvDuration parses a Go duration environment variable, falling back to def.
func EnvDuration(key string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(os.Getenv(key)); err == nil && d > 0 {
		return d
	}
	return def
}
