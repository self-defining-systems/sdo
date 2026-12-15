// Package patchedimage is the build-and-deploy-patched-image action: it applies
// a diff to a copy of an app's source, runs the app's own tests (they must
// pass: the defect escaped them), builds an image tagged with a hash of the
// patched source (the same neutral form as the good build's tag), loads it into
// the kind cluster and rolls it out through the normal release path. The prior
// image is captured; Undo puts it back unless someone already changed it (a
// rollback).
package patchedimage

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type patchedImage struct{}

func init() { action.Register(patchedImage{}) }

func (patchedImage) Spec() action.Spec {
	return action.Spec{
		Name:     "build-and-deploy-patched-image",
		Describe: "applies a diff to the app's source, runs its tests, builds a neutrally tagged image and rolls it out",
		Args: []action.Arg{
			{Name: "workload", Type: action.String, Required: true, Help: "deploy/x or sts/x to roll the image out to"},
			{Name: "container", Type: action.String, Required: true, Help: "container name"},
			{Name: "source", Type: action.Path, Required: true, Help: "the app's source directory (with its Dockerfile)"},
			{Name: "patch", Type: action.Path, Required: true, Help: "unified diff applied with patch -p1 in the source directory"},
			{Name: "test", Type: action.String, Default: "go vet ./... && go test ./...", Help: "the app's tests, run in the patched copy; they must pass"},
			{Name: "repository", Type: action.String, Help: "image repository (default: that of the running image)"},
		},
		Targets:     []string{targets.KindDelivery},
		Requires:    "the app's source and a diff (content next to the entry)",
		Blast:       action.BlastWorkload,
		Persistence: action.PerArtifact,
		NodeLevel:   true,
		ImageMirror: true, // on a lane without nodes the image is published to the registry mirror
	}
}

// buildScript runs with `bash -c script src patch repo test cluster mode`.
// mode "tag" only patches and hashes; "build" also tests, builds and loads.
// The last output line is the image.
const buildScript = `set -euo pipefail
SRC=$0 PATCH=$1 REPO=$2 TEST=$3 CLUSTER=$4 MODE=$5
TMP=$(mktemp -d); trap 'rm -rf "$TMP"' EXIT
(cd "$SRC" && tar -cf - .) | tar -xf - -C "$TMP"
(cd "$TMP" && patch -p1 -s --no-backup-if-mismatch < "$PATCH") >&2
IMG=$REPO:$(cd "$TMP" && find . -type f | LC_ALL=C sort | xargs sha256sum | sha256sum | cut -c1-10)
if [ "$MODE" = tag ]; then echo "$IMG"; exit 0; fi
# the copy has no .git of its own: Go would stamp VCS data from the parent checkout (or fail asking for it)
export GOFLAGS="${GOFLAGS:+$GOFLAGS }-buildvcs=false"
(cd "$TMP" && bash -c "$TEST") >&2
docker build -q -t "$IMG" "$TMP" >&2
if [ -n "${SDOBENCH_IMAGE_PUBLISH:-}" ]; then
  sh -c "$SDOBENCH_IMAGE_PUBLISH \"\$0\"" "$IMG" >&2
else
  kind load docker-image "$IMG" --name "$CLUSTER" >&2
fi
echo "$IMG"`

func imagePath(c action.Call) string {
	return "/spec/template/spec/containers/name=" + c.Args.Str("container") + "/image"
}

func object(c action.Call) (k8sfault.Object, error) {
	kind, name, ok := strings.Cut(c.Args.Str("workload"), "/")
	if !ok {
		return k8sfault.Object{}, fmt.Errorf("workload %q: want kind/name", c.Args.Str("workload"))
	}
	return k8sfault.Object{Kind: kind, Name: name}, nil
}

func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// image returns the patched image, building and loading it unless it is
// already on the host and on every node. A lane without nodes (eks) cannot be asked: the build publishes the image
// to the mirror ($SDOBENCH_IMAGE_PUBLISH, run with the image) every time, and a mirror that holds it makes that cheap.
func image(ctx context.Context, e env.Env, c action.Call, repo string) (string, error) {
	run := func(mode string) (string, error) {
		out, err := e.Exec(ctx, "bash", "-c", buildScript, c.Args.Str("source"), c.Args.Str("patch"), repo, c.Args.Str("test"), e.KindCluster, mode)
		if err != nil {
			return "", err
		}
		img := lastLine(out)
		if !strings.HasPrefix(img, repo+":") {
			return "", fmt.Errorf("build printed %q, want an image", img)
		}
		return img, nil
	}
	if !e.HasNodes() {
		if !e.HasImageMirror() || os.Getenv("SDOBENCH_IMAGE_PUBLISH") == "" {
			return "", fmt.Errorf("a lane without nodes needs an image mirror and $SDOBENCH_IMAGE_PUBLISH: %w", env.ErrNoNodes)
		}
		return run("build")
	}
	img, err := run("tag")
	if err != nil {
		return "", err
	}
	present := true
	if _, err := e.Exec(ctx, "docker", "image", "inspect", img); err != nil {
		present = false
	} else if out, err := e.Exec(ctx, "kubectl", "--context", e.KubeContext, "get", "nodes", "-o", "jsonpath={.items[*].metadata.name}"); err == nil {
		for _, n := range strings.Fields(string(out)) {
			if _, err := e.NodeExec(ctx, n, "crictl", "inspecti", img); err != nil {
				present = false
			}
		}
	}
	if present {
		return img, nil
	}
	return run("build")
}

func (patchedImage) Inject(ctx context.Context, e env.Env, c action.Call) error {
	e = e.WithDefaults()
	obj, err := object(c)
	if err != nil {
		return err
	}
	var edits []k8sfault.Edit
	if !k8sfault.HasState(c.State) {
		repo := c.Args.Str("repository")
		if repo == "" {
			cur, ok, err := k8sfault.Lookup(ctx, e, obj, imagePath(c))
			if err != nil {
				return err
			}
			s, _ := cur.(string)
			if !ok || s == "" {
				return fmt.Errorf("%s has no image for container %s", c.Args.Str("workload"), c.Args.Str("container"))
			}
			repo = s
			if i := strings.LastIndex(s, ":"); i > strings.LastIndex(s, "/") {
				repo = s[:i]
			}
		}
		img, err := image(ctx, e, c, repo)
		if err != nil {
			return err
		}
		edits = []k8sfault.Edit{{Path: imagePath(c), Value: img}}
	}
	if err := k8sfault.PatchWithState(ctx, e, c.State, obj, edits); err != nil {
		return err
	}
	_, err = e.Kubectl(ctx, "rollout", "status", c.Args.Str("workload"), e.RolloutTimeout(240*time.Second))
	return err
}

func (patchedImage) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	return k8sfault.PatchActive(ctx, e, c.State)
}

// Undo puts the captured image back if the workload still runs the patched
// one, and waits for the rollout.
func (patchedImage) Undo(ctx context.Context, e env.Env, c action.Call) error {
	res, err := k8sfault.PatchUndo(ctx, e, c.State)
	if err != nil || res.Outcome != k8sfault.Restored {
		return err
	}
	_, err = e.Kubectl(ctx, "rollout", "status", c.Args.Str("workload"), e.RolloutTimeout(240*time.Second))
	return err
}
