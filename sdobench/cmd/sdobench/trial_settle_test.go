package main

import (
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

func TestLastBadAfter(t *testing.T) {
	fix := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	b := func(sec, ok, failed int) checker.Bucket {
		return checker.Bucket{Start: fix.Add(time.Duration(sec) * time.Second), OK: ok, Failed: failed}
	}
	buckets := []checker.Bucket{b(-5, 0, 6), b(3, 1, 5), b(41, 2, 4), b(42, 6, 0), b(70, 0, 6)}
	if got := lastBadAfter(buckets, fix, fix.Add(60*time.Second)); got != 42 {
		t.Fatalf("last bad = %v, want 42 (the second starting 41 s after the fix ends at 42)", got)
	}
	if got := lastBadAfter(buckets[3:4], fix, fix.Add(60*time.Second)); got != 0 {
		t.Fatalf("no bad second: %v", got)
	}
}
