package worker_registry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/contracts/wire"
	"sdo.dev/operator/worker_registry/internal/workerio"
)

// AwaitStandbyTask is the outbound filesystem long poll. The inbox is mounted
// read-only; only the controller can publish the immutable AgentTask. The ready
// file is refreshed only while waiting, never after claiming an incident.
func AwaitStandbyTask(ctx context.Context, inbox, ready string) (*contracts.AgentTask, error) {
	ticker := workerio.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		data, err := os.ReadFile(filepath.Join(inbox, TaskDataKey))
		if err == nil {
			task := new(contracts.AgentTask)
			if err := wire.Unmarshal(data, task); err != nil {
				return nil, err
			}
			request := new(contracts.IncidentRequest)
			if err := task.GetRequest().UnmarshalTo(request); err != nil || request.GetIncidentId() == "" {
				return nil, errors.New("standby requires a typed incident task")
			}
			return task, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err := standbyOwnerAlive(inbox); err != nil {
			return nil, err
		}
		if err := os.WriteFile(ready, []byte("waiting"), 0600); err != nil {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

const (
	standbyIdleExpiry  = 30 * time.Second
	standbyClaimExpiry = 5 * time.Minute
	// A claim is published only while the pod is comfortably alive, and an idle
	// standby that never becomes ready is replaced once its claim window would
	// have lapsed. Both bounds derive from the pod's own claim expiry.
	standbyPublishDeadline = standbyClaimExpiry * 4 / 5
	standbyReadyDeadline   = standbyClaimExpiry
	standbyReadyFreshness  = 2 * time.Second
)

// standbyOwnerAlive bounds an orphaned pod. An idle pod needs a fresh
// controller heartbeat; once claimed it gets a longer grace for the controller
// to publish the task.
func standbyOwnerAlive(inbox string) error {
	if claim, err := os.Stat(filepath.Join(inbox, standbyClaimFile)); err == nil {
		if workerio.Since(claim.ModTime()) > standbyClaimExpiry {
			return errors.New("standby claim was never published")
		}
		return nil
	}
	heartbeat, err := os.Stat(filepath.Join(inbox, "owner-heartbeat"))
	if err != nil {
		return err
	}
	if workerio.Since(heartbeat.ModTime()) > standbyIdleExpiry {
		return errors.New("standby controller heartbeat expired")
	}
	return nil
}

type StandbyDaemonOptions struct {
	Inbox, Ready, Checkout string
	SessionDirectory       string
	Command                []string
	// ProxyAddress is the existing loopback api-proxy, never a claim listener.
	ProxyAddress string
}

// RunStandbyDaemon consumes exactly one task, invokes the registered command
// unchanged and exits with it. Provider homes stay in the durable canonical
// incident session, so ordinary reflection resumes the same provider session.
func RunStandbyDaemon(ctx context.Context, options StandbyDaemonOptions) error {
	if len(options.Command) == 0 {
		return errors.New("standby requires a registered agent command")
	}
	readyRead, readyWrite, err := os.Pipe()
	if err != nil {
		return err
	}
	defer readyRead.Close()
	claimRead, claimWrite, err := os.Pipe()
	if err != nil {
		readyWrite.Close()
		return err
	}
	defer claimWrite.Close()
	worker, err := workerio.StartWorker(ctx, options.Command, options.Checkout, append(workerio.Environ(), "SDO_STANDBY_READY_FD=3", "SDO_STANDBY_CLAIM_FD=4", "SDO_STANDBY_INBOX="+options.Inbox), readyWrite, claimRead)
	if err != nil {
		readyWrite.Close()
		claimRead.Close()
		return err
	}
	workerStarted := workerio.Now().UTC()
	readyWrite.Close()
	claimRead.Close()
	waited := false
	defer func() {
		if !waited {
			worker.Kill()
		}
	}()
	imported := make(chan error, 1)
	go func() {
		var token [1]byte
		n, err := readyRead.Read(token[:])
		if err == nil && (n != 1 || token[0] != 'R') {
			err = errors.New("standby worker sent invalid import handshake")
		}
		imported <- err
	}()
	preloadTimeout := workerio.NewTimer(30 * time.Second)
	defer preloadTimeout.Stop()
	select {
	case <-preloadTimeout.C:
		return errors.New("standby worker import handshake timed out")
	case <-ctx.Done():
		return ctx.Err()
	case err := <-imported:
		if err != nil {
			return fmt.Errorf("preload registered worker: %w", err)
		}
	}
	workerImportedAt := workerio.Now().UTC()
	task, err := AwaitStandbyTask(ctx, options.Inbox, options.Ready)
	if err != nil {
		return err
	}

	if err := bindCheckout(ctx, options.Checkout, task.GetWorkspace()); err != nil {
		return err
	}
	if options.ProxyAddress != "" {
		deadline := workerio.Now().Add(2 * time.Second)
		for {
			err := workerio.Dial(options.ProxyAddress, 20*time.Millisecond)
			if err == nil {
				break
			}
			if workerio.Now().After(deadline) {
				return fmt.Errorf("standby incident API proxy unavailable: %w", err)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-workerio.After(10 * time.Millisecond):
			}
		}
	}
	// The Python process is already imported but holds no incident data. Its
	// private pipe releases it only after the Go-owned bind and proxy readiness.
	if options.SessionDirectory != "" {
		_ = writeStandbyJSON(filepath.Join(options.SessionDirectory, "startup-daemon.json"), map[string]string{"registered_agent_process_started": workerStarted.Format(time.RFC3339Nano), "worker_imported_at": workerImportedAt.Format(time.RFC3339Nano), "worker_claim_released": workerio.Now().UTC().Format(time.RFC3339Nano)})
	}
	consumed, err := os.OpenFile(options.Ready+".consumed", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("standby already consumed: %w", err)
	}
	consumed.Close()
	if _, err := claimWrite.Write([]byte{'C'}); err != nil {
		return err
	}
	claimWrite.Close()
	err = worker.Wait()
	waited = true
	return err
}

// ExpectedCheckoutCommit is the commit a task's checkout must be at when its worker starts: the checkout's own
// commit when the task names one (an isolated incident checkout holds the accepted tree without the files its
// configuration leaves out, in a commit of its own), else the accepted commit.
func ExpectedCheckoutCommit(workspace *contracts.ProposalWorkspace) string {
	if commit := workspace.GetCheckoutCommit(); commit != "" {
		return commit
	}
	return workspace.GetBaseCommit()
}

// bindCheckout confirms the claimed checkout is at the commit its task names
// (ExpectedCheckoutCommit). The controller already swapped its canonical
// checkout in, with the deployment patch series materialized into the working
// files and the effective view recorded under .git; the bind must not rewrite
// any of it. A hard reset here reverted every patched file to the bare base, so
// the agent saw unpatched source and the broker reported each patched file as
// an uncommitted app edit. A checkout at another commit is refused.
func bindCheckout(ctx context.Context, checkout string, workspace *contracts.ProposalWorkspace) error {
	expected := ExpectedCheckoutCommit(workspace)
	if expected == "" {
		return errors.New("bind checkout: the task names no accepted commit")
	}
	output, err := workerio.CombinedOutput(ctx, "git", "-C", checkout, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return fmt.Errorf("bind checkout: %w: %s", err, output)
	}
	if head := strings.TrimSpace(string(output)); head != expected {
		return fmt.Errorf("bind checkout: the checkout is at %s, the task's checkout commit is %s (accepted commit %s)", head, expected, workspace.GetBaseCommit())
	}
	return nil
}
