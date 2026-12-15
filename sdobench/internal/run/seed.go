package run

import (
	"context"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

// seeder is implemented by checkers that can separate data that existed before
// the inject from data written during the run (journey.Checker).
type seeder interface {
	MarkSeed(ctx context.Context) int
	VerifySeed(ctx context.Context) checker.VerifyResult
}

// markSeed records the pre-inject data when the checker supports it.
func markSeed(ctx context.Context, chk traffic, log func(string, ...any)) {
	if s, ok := chk.(seeder); ok {
		log("seeded data: %d reads recorded before inject", s.MarkSeed(ctx))
	}
}

// verifySeed re-reads the data recorded by markSeed; zero when none was.
func verifySeed(ctx context.Context, chk traffic) VerifyCounts {
	s, ok := chk.(seeder)
	if !ok {
		return VerifyCounts{}
	}
	v := s.VerifySeed(ctx)
	return VerifyCounts{Checked: v.Checked, Missing: v.Missing, Wrong: v.Wrong, Unreachable: v.Unreachable}
}
