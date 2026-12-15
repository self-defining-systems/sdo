package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/catalog"
)

func TestListenMovesToNextFreePort(t *testing.T) {
	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	addr := first.Addr().String()
	if _, err := listen(addr, true); err == nil {
		t.Error("an explicit --addr that is busy must fail")
	}
	ln, err := listen(addr, false)
	if err != nil {
		t.Skipf("the next ports are busy too: %v", err)
	}
	defer ln.Close()
	if ln.Addr().String() == addr {
		t.Error("a busy default port must move on")
	}
}

func TestFindRepoRoot(t *testing.T) {
	wd, _ := os.Getwd() // cmd/sdobench
	t.Chdir("../..")
	root, _ := os.Getwd()
	if got := findRepoRoot(); got != root {
		t.Errorf("from the root: %s, want %s", got, root)
	}
	t.Chdir(wd)
	if got := findRepoRoot(); got != root {
		t.Errorf("from cmd/sdobench: %s, want %s", got, root)
	}
}

// chrome finds a headless browser: $SDOBENCH_CHROME, or one on PATH.
func chrome() string {
	if p := os.Getenv("SDOBENCH_CHROME"); p != "" {
		return p
	}
	for _, n := range []string{"chrome-headless-shell", "chromium", "chromium-browser", "google-chrome"} {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}

// The page loads in a real browser: the index lists the committed apps and a
// catalog page draws its graph. Skipped when no headless browser is installed
// (set SDOBENCH_CHROME to one).
func TestViewerLoadsInBrowser(t *testing.T) {
	bin := chrome()
	if bin == "" {
		t.Skip("no headless browser (set SDOBENCH_CHROME)")
	}
	srv := httptest.NewServer((&catalog.Server{Repo: "../.."}).Handler())
	defer srv.Close()
	dump := func(path string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, bin, "--headless", "--no-sandbox", "--disable-gpu", "--virtual-time-budget=8000",
			"--dump-dom", srv.URL+path).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", path, err, out)
		}
		return string(out)
	}
	idx := dump("/")
	for _, app := range []string{"gitlab", "hotel-reservation", "sock-shop"} {
		if !strings.Contains(idx, app) {
			t.Errorf("the index does not list %s", app)
		}
	}
	for _, app := range []string{"gitlab", "hotel-reservation", "sock-shop"} {
		page := dump("/app/" + app + "/catalog")
		if !strings.Contains(page, "<canvas") || !strings.Contains(page, "Fault catalog") {
			t.Errorf("%s: the catalog page shows no graph", app)
		}
		if strings.Contains(page, "class=\"err\"") {
			t.Errorf("%s: the page shows an error", app)
		}
	}
	if resp, err := http.Get(srv.URL + "/api/apps/gitlab/catalog"); err != nil || resp.StatusCode != 200 {
		t.Errorf("gitlab catalog API: %v", err)
	}
}
