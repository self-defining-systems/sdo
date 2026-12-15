// Package retagimage is the retag-image action: it gives a workload's running
// image a new tag in the same repository (the same bytes under a neutral,
// hash-like tag, as a rebuild of unchanged source would get), loads it into
// the kind cluster and rolls it out through the normal release path. The
// prior image is captured; Undo puts it back unless someone already changed
// it (a rollback). Users see nothing; an operator sees a recent rollout.
package retagimage

import (
	"context"
	"fmt"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/action"
	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/k8sfault"
	"github.com/self-defining-systems/sdo/sdobench/internal/targets"
)

type retagImage struct{}

func init() { action.Register(retagImage{}) }

func (retagImage) Spec() action.Spec {
	return action.Spec{
		Name:     "retag-image",
		Describe: "rolls a workload out with its own image under a new tag (same content), capturing the prior image",
		Args: []action.Arg{
			{Name: "workload", Type: action.String, Required: true, Help: "deploy/x or sts/x to roll the image out to"},
			{Name: "container", Type: action.String, Required: true, Help: "container name"},
			{Name: "tag", Type: action.String, Required: true, Help: "the new tag; bind it to {{instance.hash}} so it names nothing"},
		},
		Targets:     []string{targets.KindDelivery},
		Requires:    "the running image is on the host's docker (it is loaded into the kind nodes from there)",
		Blast:       action.BlastWorkload,
		Persistence: action.PerArtifact,
		NodeLevel:   true,
	}
}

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

// repository is an image reference without its tag or digest.
func repository(img string) string {
	if i := strings.Index(img, "@"); i > 0 {
		img = img[:i]
	}
	if i := strings.LastIndex(img, ":"); i > strings.LastIndex(img, "/") {
		return img[:i]
	}
	return img
}

func (retagImage) Inject(ctx context.Context, e env.Env, c action.Call) error {
	e = e.WithDefaults()
	obj, err := object(c)
	if err != nil {
		return err
	}
	var edits []k8sfault.Edit
	if !k8sfault.HasState(c.State) {
		cur, ok, err := k8sfault.Lookup(ctx, e, obj, imagePath(c))
		if err != nil {
			return err
		}
		s, _ := cur.(string)
		if !ok || s == "" {
			return fmt.Errorf("%s has no image for container %s", c.Args.Str("workload"), c.Args.Str("container"))
		}
		img := repository(s) + ":" + c.Args.Str("tag")
		if _, err := e.Exec(ctx, "docker", "tag", s, img); err != nil {
			return fmt.Errorf("tag %s as %s: %w", s, img, err)
		}
		if _, err := e.Exec(ctx, "kind", "load", "docker-image", img, "--name", e.KindCluster); err != nil {
			return fmt.Errorf("load %s: %w", img, err)
		}
		edits = []k8sfault.Edit{{Path: imagePath(c), Value: img}}
	}
	if err := k8sfault.PatchWithState(ctx, e, c.State, obj, edits); err != nil {
		return err
	}
	_, err = e.Kubectl(ctx, "rollout", "status", c.Args.Str("workload"), "--timeout=240s")
	return err
}

func (retagImage) Active(ctx context.Context, e env.Env, c action.Call) (bool, error) {
	return k8sfault.PatchActive(ctx, e, c.State)
}

// Undo puts the captured image back if the workload still runs the new tag,
// and waits for the rollout. The extra tag is left on the host (it is the
// same image; the next inject reuses it).
func (retagImage) Undo(ctx context.Context, e env.Env, c action.Call) error {
	res, err := k8sfault.PatchUndo(ctx, e, c.State)
	if err != nil || res.Outcome != k8sfault.Restored {
		return err
	}
	_, err = e.Kubectl(ctx, "rollout", "status", c.Args.Str("workload"), "--timeout=240s")
	return err
}

// Footprint: the container image of the workload, set in a rollout.
func (retagImage) Footprint(a action.Args) []action.Mark {
	w := a.Str("workload")
	return []action.Mark{{Kind: action.Changes, On: w}, {Kind: action.Field, On: w + " " + imagePath(action.Call{Args: a})}, {Kind: action.Rollout, On: w}}
}
