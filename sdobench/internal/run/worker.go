package run

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// A remote lane is an sdobench worker on another host, started over ssh. It
// owns one lane there (its namespace on its cluster) and runs one job at a
// time: the suite writes a WorkerJob as one JSON line to its stdin, the
// worker runs it with One on its own host (traffic, kubectl and docker are
// all local to that host's cluster) and writes the Record as one JSON line
// to its stdout. Its log goes to stderr. Closing stdin cancels a running job
// (its fault is undone) and ends the worker.

// WorkerJob is one job sent to a worker: what Job carries, minus the fault
// value, which the worker rebuilds from Spec or from the IDs.
type WorkerJob struct {
	Fault      string          `json:"fault"`
	Operator   string          `json:"operator"`
	Seed       int             `json:"seed"`
	Template   string          `json:"template,omitempty"`
	Screen     bool            `json:"screen,omitempty"`
	ScreenedAs string          `json:"screened_as,omitempty"`
	Spec       json.RawMessage `json:"spec,omitempty"`
}

// ToWorker turns a job into the line a worker reads.
func (j Job) ToWorker() WorkerJob {
	return WorkerJob{Fault: j.Fault, Operator: j.Operator, Seed: j.Seed, Template: j.Template, Screen: j.Screen, ScreenedAs: j.ScreenedAs, Spec: j.Spec}
}

// Serve is the worker loop: read a job line, run it, write the record line.
// It returns at the end of input. ctx is cancelled for a running job when
// the input ends early (the suite went away).
func Serve(ctx context.Context, in io.Reader, out io.Writer, run func(context.Context, WorkerJob) Record) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lines := make(chan []byte)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(in)
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		for sc.Scan() {
			b := append([]byte(nil), sc.Bytes()...)
			select {
			case lines <- b:
			case <-ctx.Done():
				return
			}
		}
		cancel() // input closed: stop whatever is running
	}()
	enc := json.NewEncoder(out)
	for line := range lines {
		var j WorkerJob
		var rec Record
		if err := json.Unmarshal(line, &j); err != nil {
			rec = Record{Error: "worker: bad job line: " + err.Error()}
		} else {
			rec = run(ctx, j)
		}
		if err := enc.Encode(rec); err != nil {
			return err
		}
	}
	return nil
}

// Remote is the suite's side of one worker. Start launches it (for example
// `ssh HOST sdobench worker ...`) and returns its stdin and stdout; stop ends
// it. A worker that fails is started again for the next job.
type Remote struct {
	Start func(ctx context.Context) (stdin io.WriteCloser, stdout io.Reader, stop func() error, err error)

	mu    sync.Mutex
	in    io.WriteCloser
	out   *bufio.Reader
	stop  func() error
	kill  context.CancelFunc // ends the worker's process (the ssh) at once
	alive bool
}

// WorkerGrace is how long a worker may take, after its stdin closed, to undo
// its fault, send its record and exit before its process is killed (a killed
// ssh still ends the remote worker, which then undoes its fault itself).
var WorkerGrace = 10 * time.Minute

// Do sends one job and waits for its record. A failure of the worker or the
// connection gives an invalid record (the job is not retried).
func (r *Remote) Do(ctx context.Context, j WorkerJob) Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	fail := func(err error) Record {
		r.close()
		return Record{Fault: j.Fault, Operator: j.Operator, Seed: j.Seed, Template: j.Template, InvalidReason: InvalidWorker, Error: "remote worker: " + err.Error()}
	}
	if !r.alive {
		sctx, kill := context.WithCancel(context.WithoutCancel(ctx))
		in, out, stop, err := r.Start(sctx)
		if err != nil {
			kill()
			return fail(err)
		}
		r.in, r.out, r.stop, r.kill, r.alive = in, bufio.NewReaderSize(out, 1<<20), stop, kill, true
	}
	b, _ := json.Marshal(j)
	if _, err := r.in.Write(append(b, '\n')); err != nil {
		return fail(err)
	}
	type result struct {
		line []byte
		err  error
	}
	got := make(chan result, 1)
	go func() {
		line, err := r.out.ReadBytes('\n')
		got <- result{line, err}
	}()
	var res result
	select {
	case res = <-got:
	case <-ctx.Done():
		// Closing stdin makes the worker cancel the job, undo the fault and
		// send what it has; wait for that.
		_ = r.in.Close()
		select {
		case res = <-got:
		case <-time.After(WorkerGrace):
			r.kill()
			res = result{err: fmt.Errorf("no record %s after the job was cancelled; worker killed", WorkerGrace)}
		}
	}
	if res.err != nil && len(res.line) == 0 {
		return fail(res.err)
	}
	var rec Record
	if err := json.Unmarshal(res.line, &rec); err != nil {
		return fail(fmt.Errorf("bad record line: %w", err))
	}
	if ctx.Err() != nil {
		r.close()
	}
	return rec
}

// Close ends the worker.
func (r *Remote) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.close()
}

func (r *Remote) close() error {
	if !r.alive {
		return nil
	}
	r.alive = false
	err := r.in.Close()
	if r.stop != nil {
		done := make(chan error, 1)
		go func() { done <- r.stop() }()
		select {
		case serr := <-done:
			err = errors.Join(err, serr)
		case <-time.After(WorkerGrace):
			r.kill()
			err = errors.Join(err, <-done)
		}
	}
	if r.kill != nil {
		r.kill()
	}
	return err
}
