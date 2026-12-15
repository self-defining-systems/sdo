package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
)

// remotePrelude starts every command sdobench runs on a remote host: Go on
// PATH, and Go's caches next to the repository (not in a home directory that
// may be slow or small), unless the host sets its own.
func remotePrelude(path string) string {
	return "export PATH=$HOME/.local/go/bin:$HOME/.local/bin:$PATH; cd " + path +
		` && export GOCACHE="${GOCACHE:-$(dirname "$PWD")/.gocache}" GOPATH="${GOPATH:-$(dirname "$PWD")/.gopath}"`
}

// sshArgs is the ssh command line for one remote shell command.
func sshArgs(host, remote string) []string {
	return []string{"ssh", "-o", "BatchMode=yes", "-o", "ServerAliveInterval=30", "-o", "ConnectTimeout=20", host, remote}
}

// sshSDOBench runs `bin/sdobench ARGS` in the repository at path on host and
// returns its stdout.
func sshSDOBench(ctx context.Context, host, path string, args ...string) (string, error) {
	remote := remotePrelude(path) + " && bin/sdobench"
	for _, a := range args {
		remote += " " + shellQuote(a)
	}
	a := sshArgs(host, remote)
	cmd := exec.CommandContext(ctx, a[0], a[1:]...)
	cmd.Stderr = &prefixWriter{w: os.Stderr, prefix: "[" + host + "] "}
	env.KillGroup(cmd)
	out, err := cmd.Output()
	return string(out), err
}

// remoteRoom asks a remote host for its cluster's free pod room.
func remoteRoom(ctx context.Context, host, path, cluster string, skip []string) (int, error) {
	out, err := sshSDOBench(ctx, host, path, "pod-room", "--cluster", cluster, "--skip", strings.Join(skip, ","))
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// checkoutRoot is where the repository's checkout goes on the host so that the
// sdobench tree lands at path: path itself when sdobench is the repository, else
// path without the tree's place in its repository (prefix, as `git rev-parse
// --show-prefix` prints it), which path must end with.
func checkoutRoot(path, prefix string) (string, error) {
	sub := strings.TrimSuffix(prefix, "/")
	if sub == "" {
		return path, nil
	}
	clean := filepath.Clean(path)
	root, ok := strings.CutSuffix(clean, "/"+sub)
	if !ok || root == "" {
		return "", fmt.Errorf("host setup: the sdobench tree is %s/ in its repository, so the path must end with /%s (got %s)", sub, sub, path)
	}
	return root, nil
}

// runHost implements `sdobench host setup HOST:/path [--commit REV] [--packs a,b] [--cluster C]`.
//
// It makes HOST ready to run lanes, and is safe to run again: the repository
// is brought to exactly REV with this tree at PATH (a git bundle sent over ssh;
// nothing is pushed anywhere; inside a larger repository PATH ends with the
// tree's place in it, as in /srv/sdo/sdobench), bin/sdobench is built, the kind cluster is created or
// brought to deploy/kind.yaml's settings (deploy/cluster-up.sh), and each
// pack's images script builds or pulls its images and loads them. Results,
// baselines and kept lanes under PATH/results are left alone.
func runHost(args []string) int {
	if len(args) < 2 || args[0] != "setup" {
		fmt.Fprintln(os.Stderr, "usage: sdobench host setup HOST:/path [--commit REV] [--packs examples/shop,...] [--cluster sdobench]")
		return 2
	}
	target := args[1]
	fs := flag.NewFlagSet("host setup", flag.ContinueOnError)
	rev := fs.String("commit", "HEAD", "commit to put on the host (uncommitted changes are not sent)")
	packs := fs.String("packs", "examples/shop,examples/hotel-reservation,examples/social-network,examples/train-ticket", "app packs (paths in the repository) whose images to prepare")
	cluster := fs.String("cluster", defaultCluster(), "kind cluster on the host (default $SDOBENCH_KIND_CLUSTER, else sdobench)")
	if err := fs.Parse(args[2:]); err != nil {
		return 2
	}
	host, path, ok := strings.Cut(target, ":")
	if !ok || host == "" || path == "" || !filepath.IsAbs(path) {
		fmt.Fprintln(os.Stderr, "host setup: want HOST:/absolute/path")
		return 2
	}
	root := repoRoot()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	step := func(name string) func() {
		start := time.Now()
		fmt.Fprintf(os.Stderr, "host setup %s: %s ...\n", host, name)
		return func() {
			fmt.Fprintf(os.Stderr, "host setup %s: %s done in %s\n", host, name, time.Since(start).Round(time.Second))
		}
	}

	// 1. The repository at REV, checked out so that this tree lands at path.
	prefix, err := gitOut(ctx, root, "rev-parse", "--show-prefix")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	checkout, err := checkoutRoot(path, prefix)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	done := step("sync repository")
	sha, err := gitOut(ctx, root, "rev-parse", "--verify", *rev+"^{commit}")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if dirty, _ := gitOut(ctx, root, "status", "--porcelain", "--untracked-files=no"); dirty != "" {
		fmt.Fprintf(os.Stderr, "host setup: note: uncommitted changes are not sent; the host gets %s\n", sha[:12])
	}
	bundle, err := os.CreateTemp("", "sdobench-*.bundle")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	bundle.Close()
	defer os.Remove(bundle.Name())
	ref := "refs/sdobench-sync/" + sha
	if _, err := gitOut(ctx, root, "update-ref", ref, sha); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_, err = gitOut(ctx, root, "bundle", "create", bundle.Name(), ref)
	_, _ = gitOut(ctx, root, "update-ref", "-d", ref)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	sync := fmt.Sprintf(`set -e; mkdir -p %[1]s; cd %[1]s; [ -d .git ] || git init -q
cat > .git/sdobench-sync.bundle
git fetch -q .git/sdobench-sync.bundle %[2]s
git checkout -q -f --detach %[3]s
rm -f .git/sdobench-sync.bundle
git log --oneline -1`, shellQuote(checkout), ref, sha)
	if err := sshRun(ctx, host, sync, bundle.Name()); err != nil {
		fmt.Fprintln(os.Stderr, "sync:", err)
		return 1
	}
	done()

	// 2. Build, 3. cluster, 4. images.
	done = step("build bin/sdobench and bin/sdobench-bench")
	if err := sshRun(ctx, host, remotePrelude(path)+" && make build", ""); err != nil {
		fmt.Fprintln(os.Stderr, "build:", err)
		return 1
	}
	done()
	done = step("kind cluster " + *cluster)
	if err := sshRun(ctx, host, remotePrelude(path)+" && KIND_CLUSTER="+shellQuote(*cluster)+" deploy/cluster-up.sh", ""); err != nil {
		fmt.Fprintln(os.Stderr, "cluster:", err)
		return 1
	}
	done()
	for _, p := range splitList(*packs) {
		done = step("images of " + p)
		if _, err := apppack.Load(filepath.Join(root, p)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err := sshRun(ctx, host, remotePrelude(path)+" && bin/sdobench app images --pack "+shellQuote(p)+" --cluster "+shellQuote(*cluster), ""); err != nil {
			fmt.Fprintf(os.Stderr, "images of %s: %v\n", p, err)
			return 1
		}
		done()
	}
	room, err := remoteRoom(ctx, host, path, *cluster, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "pod room:", err)
		return 1
	}
	fmt.Printf("%s:%s ready at %s; cluster %s has room for %d more pods\n", host, path, sha[:12], *cluster, room)
	return 0
}

// sshRun runs a shell command on host, with the file stdin (if any) as its
// input, streaming its output to stderr.
func sshRun(ctx context.Context, host, remote, stdin string) error {
	a := sshArgs(host, remote)
	cmd := exec.CommandContext(ctx, a[0], a[1:]...)
	w := &prefixWriter{w: os.Stderr, prefix: "[" + host + "] "}
	cmd.Stdout, cmd.Stderr = w, w
	if stdin != "" {
		f, err := os.Open(stdin)
		if err != nil {
			return err
		}
		defer f.Close()
		cmd.Stdin = f
	}
	env.KillGroup(cmd)
	return cmd.Run()
}

func gitOut(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := env.Env{}.Exec(ctx, "git", append([]string{"-C", dir}, args...)...)
	return strings.TrimSpace(string(out)), err
}
