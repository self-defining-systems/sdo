package run

import (
	"context"
	"testing"
	"time"
)

// At most n full deploys run at once on a host, whichever suite or worker
// process starts them: a lane that wants to deploy past the cap waits until
// one finishes. A burst of simultaneous deploys (every lane of every suite
// starting at once) slowed rollouts and pod restarts on the whole host, and the
// runs measured meanwhile were the noisy ones (docs/reliability.md, finding 37).
func TestDeploySlotsCapConcurrentDeploys(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	r1, err := takeDeploySlot(ctx, dir, 2, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := takeDeploySlot(ctx, dir, 2, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if r, err := takeDeploySlot(short, dir, 2, 10*time.Millisecond); err == nil {
		r()
		t.Fatal("a third deploy got a slot while two of two were taken")
	}
	got := make(chan error, 1)
	go func() {
		r3, err := takeDeploySlot(ctx, dir, 2, 10*time.Millisecond)
		if err == nil {
			r3()
		}
		got <- err
	}()
	time.Sleep(50 * time.Millisecond)
	r1()
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a freed slot was not taken")
	}
	r2()
}

// A cap of 0 means no cap (and no lock files).
func TestDeploySlotsZeroIsUnlimited(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 5; i++ {
		if _, err := takeDeploySlot(context.Background(), dir, 0, time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
}
