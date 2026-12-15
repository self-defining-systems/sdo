package main

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"

	"github.com/self-defining-systems/sdo/sdobench/internal/bench"
	"github.com/self-defining-systems/sdo/sdobench/internal/catalog"
	"github.com/self-defining-systems/sdo/sdobench/internal/dash"
)

const defaultViewAddr = "127.0.0.1:8088"

// runView implements `sdobench view [--addr A] [--open] [--watch] [--repo DIR] [--results DIR] [--bench ROOT]`:
// the catalog and Runs viewer, served from the working tree. It needs no cluster and
// no Node: the page is embedded and the data is computed on request.
func runView(args []string) int {
	fs := flag.NewFlagSet("view", flag.ContinueOnError)
	addr := fs.String("addr", defaultViewAddr, "listen address (localhost only by default); without it a busy port moves to the next free one")
	open := fs.Bool("open", false, "open the page in a browser when one can be started")
	watch := fs.Bool("watch", false, "reload open pages when a template, fault, composite, journey, snapshot or run file changes")
	repo := fs.String("repo", "", "repository root (default: found upward from the current directory)")
	results := fs.String("results", "", "results directory with runs.jsonl files for measured impact (default: ./results under the repo, when it exists)")
	benchFlag := fs.String("bench", "", "an sdobench-bench results root for the Runs tab (default: $SDOBENCH_BENCH_ROOT, else the root a running sdobench-bench manager recorded; read only)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	explicitAddr := false
	fs.Visit(func(f *flag.Flag) { explicitAddr = explicitAddr || f.Name == "addr" })
	root := *repo
	if root == "" {
		root = findRepoRoot()
	}
	res := *results
	if res == "" {
		if st, err := os.Stat(filepath.Join(root, "results")); err == nil && st.IsDir() {
			res = filepath.Join(root, "results")
		}
	}
	srv := &catalog.Server{Repo: root, Results: res, Watch: *watch}
	if _, err := os.Stat(filepath.Join(root, "examples")); err != nil {
		fmt.Fprintf(os.Stderr, "view: no examples/ directory under %s: run from the repository root or pass --repo\n", root)
		return 1
	}
	ln, err := listen(*addr, explicitAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "view:", err)
		return 1
	}
	url := "http://" + ln.Addr().String() + "/"
	fmt.Printf("sdobench catalog viewer: %s\n", url)
	if res != "" {
		fmt.Printf("  measured impact from %s\n", res)
	}
	if *watch {
		fmt.Println("  watching templates, packs and results: open pages reload on a change")
	}
	if host, port, _ := net.SplitHostPort(ln.Addr().String()); host == "127.0.0.1" || host == "::1" {
		fmt.Printf("  on a remote host: ssh -L %s:localhost:%s <host>, then open http://localhost:%s/\n", port, port, port)
	}
	handler := srv.Handler()
	benchRoot, benchSource := bench.ResolveRoot(*benchFlag, os.Getenv("SDOBENCH_BENCH_ROOT"), bench.PointerPath(os.Getenv))
	if benchRoot != "" {
		if _, err := os.Stat(filepath.Join(benchRoot, "hosts.yaml")); err != nil {
			fmt.Fprintf(os.Stderr, "view: %s (from %s) is not an sdobench-bench root (no hosts.yaml)\n", benchRoot, benchSource)
			return 1
		}
		abs, _ := filepath.Abs(benchRoot)
		ds := &dash.Server{Root: bench.Root(abs), Repo: root}
		mux := http.NewServeMux()
		mux.Handle("/api/bench", ds.Handler())
		mux.Handle("/api/bench/", ds.Handler())
		mux.Handle("/", handler)
		handler = mux
		fmt.Printf("  runs of the bench root %s, from %s (Runs tab)\n", abs, benchSource)
	} else {
		fmt.Println("  no sdobench-bench root found: the Runs tab is empty (pass --bench DIR or set $SDOBENCH_BENCH_ROOT)")
	}
	srv.StartWatch()
	if *open {
		if err := openBrowser(url); err != nil {
			fmt.Println("  (no browser opened: " + err.Error() + ")")
		}
	}
	if err := http.Serve(ln, handler); err != nil {
		fmt.Fprintln(os.Stderr, "view:", err)
		return 1
	}
	return 0
}

// listen binds addr; when the address was not asked for, a busy default port
// moves up to the next free one.
func listen(addr string, explicit bool) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err == nil || explicit {
		return ln, err
	}
	host, p, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(p)
	for i := 1; i <= 20; i++ {
		if l, e := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port+i))); e == nil {
			return l, nil
		}
	}
	return nil, fmt.Errorf("%w (no free port from %d to %d: pass --addr)", err, port, port+20)
}

// findRepoRoot walks up from the current directory to the first one that has
// templates/ and examples/ (the repository root); "." when there is none.
func findRepoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return "."
	}
	for d := dir; ; d = filepath.Dir(d) {
		_, e1 := os.Stat(filepath.Join(d, "templates"))
		_, e2 := os.Stat(filepath.Join(d, "examples"))
		if e1 == nil && e2 == nil {
			return d
		}
		if filepath.Dir(d) == d {
			return dir
		}
	}
}

// openBrowser starts the system's browser; it fails on a host with no
// display (a remote shell), which is not an error for the server.
func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "linux":
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return errors.New("no display; forward the port with ssh -L")
		}
		cmd = exec.Command("xdg-open", url)
	default:
		return errors.New("unsupported system")
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
