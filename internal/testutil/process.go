package testutil

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
)

// ProcessExit describes an observed child-process exit.
type ProcessExit struct {
	Code int
	Err  error
}

// ControlledProcess owns a local child process and guarantees test cleanup.
type ControlledProcess struct {
	command *exec.Cmd
	exited  chan ProcessExit
	done    chan struct{}
	mu      sync.Mutex
	started bool
}

// NewControlledProcess prepares, but does not start, a local child process.
func NewControlledProcess(
	ctx context.Context,
	t testing.TB,
	name string,
	args ...string,
) *ControlledProcess {
	t.Helper()
	process := &ControlledProcess{
		command: exec.CommandContext(ctx, name, args...), //nolint:gosec // Test helper intentionally executes its caller-supplied command.
		exited:  make(chan ProcessExit, 1),
		done:    make(chan struct{}),
	}
	t.Cleanup(func() {
		process.mu.Lock()
		started := process.started
		process.mu.Unlock()
		if !started {
			return
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := process.Stop(stopCtx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("stop child process: %v", err)
		}
	})
	return process
}

// SetEnv sets the complete child environment before Start.
func (p *ControlledProcess) SetEnv(environment []string) {
	p.command.Env = append([]string(nil), environment...)
}

// SetOutput sets optional stdout and stderr sinks. Output is not retained by
// default so fixtures cannot accidentally preserve credential plaintext.
func (p *ControlledProcess) SetOutput(stdout, stderr io.Writer) {
	p.command.Stdout = stdout
	p.command.Stderr = stderr
}

// Start launches the process and begins asynchronous exit capture.
func (p *ControlledProcess) Start() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started {
		return errors.New("testutil: controlled process already started")
	}
	if err := p.command.Start(); err != nil {
		return err
	}
	p.started = true
	go func() {
		err := p.command.Wait()
		code := 0
		if err != nil {
			if exitError, ok := errors.AsType[*exec.ExitError](err); ok {
				code = exitError.ExitCode()
			} else {
				code = -1
			}
		}
		p.exited <- ProcessExit{Code: code, Err: err}
		close(p.exited)
		close(p.done)
	}()
	return nil
}

// Exited reports the process exit exactly once and then closes.
func (p *ControlledProcess) Exited() <-chan ProcessExit { return p.exited }

// Stop requests a graceful exit and kills the process if ctx expires.
func (p *ControlledProcess) Stop(ctx context.Context) error {
	select {
	case <-p.done:
		return nil
	default:
	}
	if p.command.Process == nil {
		return nil
	}
	_ = p.command.Process.Signal(os.Interrupt)
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		if err := p.command.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return err
		}
		<-p.done
		return ctx.Err()
	}
}
