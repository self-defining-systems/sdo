package apppack

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// Pack scripts get a work directory of their own lane: the same namespace on
// two clusters gets two directories, and the directory exists.
func TestScriptsGetAWorkDirPerLane(t *testing.T) {
	old := script
	t.Cleanup(func() { script = old })
	var got []string
	script = func(_ context.Context, _ string, environ []string, _ string, _ io.Writer) error {
		for _, kv := range environ {
			if v, ok := strings.CutPrefix(kv, "WORK_DIR="); ok {
				got = append(got, v)
			}
		}
		return nil
	}
	state := t.TempDir()
	p := &Pack{Dir: t.TempDir(), Up: "up.sh"}
	for _, c := range []string{"c1", "c2"} {
		if err := p.Deploy(context.Background(), env.Env{KindCluster: c, Namespace: "app1", StateDir: state}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 2 || got[0] == got[1] || !strings.HasPrefix(got[0], filepath.Join(state, "work")) {
		t.Fatalf("work dirs %v", got)
	}
	if st, err := os.Stat(got[0]); err != nil || !st.IsDir() {
		t.Fatalf("work dir not made: %v", err)
	}
}
