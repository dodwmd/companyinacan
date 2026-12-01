package cluster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// ExecExecutor runs commands on the local machine. Stderr is copied to Stderr (if set)
// and included in returned errors.
type ExecExecutor struct {
	Stderr io.Writer
}

// Run implements Executor.
func (e ExecExecutor) Run(ctx context.Context, c Cmd) (string, error) {
	run := ctx
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		run, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(run, c.Name, c.Args...) //nolint:gosec // fixed binaries (k3d, kubectl); arguments come from validated Config
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	// A child of the killed command may keep the pipes open; do not wait for it.
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if err != nil && ctx.Err() == nil && errors.Is(run.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("timed out after %s: %w", c.Timeout, err)
	}
	if e.Stderr != nil {
		_, _ = io.Copy(e.Stderr, bytes.NewReader(errb.Bytes()))
	}
	if err != nil {
		if msg := strings.TrimSpace(errb.String()); msg != "" {
			return out.String(), fmt.Errorf("%w: %s", err, msg)
		}
		return out.String(), err
	}
	return out.String(), nil
}
