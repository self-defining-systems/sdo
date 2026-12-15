package run

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// DefaultMaxDeploys is the flag default of --max-deploys: full deploys that
// may run at once on one host.
const DefaultMaxDeploys = 4

// deploySlotsDir is where the host-wide deploy slots live (under the
// repository, next to the suites' shared-resource locks).
func deploySlotsDir(repoRoot string) string {
	if repoRoot == "" {
		repoRoot = "."
	}
	return filepath.Join(repoRoot, "results", "locks", "deploys")
}

// takeDeploySlot waits for one of n host-wide deploy slots (an flock on
// dir/slot-<i>.lock, so every suite and worker process using the same
// directory shares them, and a slot is freed when its process dies) and
// returns the func that frees it. n <= 0 means no cap.
func takeDeploySlot(ctx context.Context, dir string, n int, poll time.Duration) (release func(), err error) {
	if n <= 0 {
		return func() {}, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("deploy slots: %w", err)
	}
	for {
		for i := 0; i < n; i++ {
			f, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("slot-%d.lock", i)), os.O_CREATE|os.O_RDWR, 0o644)
			if err != nil {
				return nil, fmt.Errorf("deploy slots: %w", err)
			}
			if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
				return func() {
					_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
					f.Close()
				}, nil
			}
			f.Close()
		}
		if !sleep(ctx, poll) {
			return nil, ctx.Err()
		}
	}
}
