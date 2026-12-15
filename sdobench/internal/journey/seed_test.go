package journey

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const seedChecks = `
seed_checks:
  - name: known-record
    request: {path: /records/known}
    expect: {status: [200], body_contains: ['"user":"alice"']}
  - name: broken-from-the-start
    request: {path: /records/never-existed}
    expect: {status: [200]}
`

func TestSeedChecksAndWarmupWrites(t *testing.T) {
	app := newFakeApp()
	app.records["known"] = "alice"
	srv := httptest.NewServer(app.handler())
	defer srv.Close()
	spec, err := ParseSpec([]byte(fakeSpec + seedChecks))
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(spec, Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	runFor(t, c, 1200*time.Millisecond)
	ctx := context.Background()

	// A check that fails before the inject is not held against the fault.
	kept := c.MarkSeed(ctx)
	writes := len(c.Results().Confirmed)
	if want := min(writes, seedMax) + 1; kept != want {
		t.Fatalf("seeded %d, want %d (%d writes + the passing check)", kept, want, writes)
	}
	if v := c.VerifySeed(ctx); v.Checked != kept || v.Missing+v.Wrong+v.Unreachable != 0 {
		t.Fatalf("clean seed verify: %+v", v)
	}

	// Pre-existing data lost or changed during the run shows up, split from new writes.
	app.mu.Lock()
	delete(app.records, "known")
	app.mu.Unlock()
	v := c.VerifySeed(ctx)
	if v.Missing != 1 || v.Wrong != 0 || len(v.Details) != 1 || !strings.Contains(v.Details[0], "seed check known-record") {
		t.Fatalf("lost seed: %+v", v)
	}
	app.mu.Lock()
	app.records["known"] = "mallory"
	app.mu.Unlock()
	if v := c.VerifySeed(ctx); v.Wrong != 1 || v.Missing != 0 {
		t.Fatalf("changed seed: %+v", v)
	}
}

func TestSeedIsFixedAtMarkTime(t *testing.T) {
	app := newFakeApp()
	c, done := newChecker(t, app)
	defer done()
	runFor(t, c, 600*time.Millisecond)
	n := c.MarkSeed(context.Background())
	runFor2 := len(c.Results().Confirmed)
	if n != min(runFor2, seedMax) {
		t.Fatalf("seeded %d of %d", n, runFor2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	_ = c.Run(ctx)
	if v := c.VerifySeed(context.Background()); v.Checked != n {
		t.Fatalf("writes after MarkSeed must not join the seed: %d != %d", v.Checked, n)
	}
}

func TestSeedChecksValidated(t *testing.T) {
	for name, extra := range map[string]string{
		"no name":   "\nseed_checks:\n  - request: {path: /x}\n",
		"bad path":  "\nseed_checks:\n  - name: a\n    request: {path: x}\n",
		"duplicate": "\nseed_checks:\n  - name: a\n    request: {path: /x}\n  - name: a\n    request: {path: /y}\n",
		"unknown":   "\nseed_checks:\n  - name: a\n    request: {path: \"/x/{{nope}}\"}\n",
	} {
		if _, err := ParseSpec([]byte(fakeSpec + extra)); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}
