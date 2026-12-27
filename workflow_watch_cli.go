//go:build !stage1

package main

import (
	"context"
	"fmt"
)

// workflowWatchExit ends the process with a section 11 --once status. An empty error means the utility already spoke.
type workflowWatchExit struct {
	code int
	err  error
}

func (e workflowWatchExit) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	return ""
}

func (e workflowWatchExit) Unwrap() error { return e.err }

func (e workflowWatchExit) exitCode() int { return e.code }

func workflowWatchCLIResult(once bool, r workflowWatchResult, err error) error {
	if err != nil {
		if once {
			return workflowWatchExit{code: 2, err: err}
		}
		return err
	}
	switch r.Verdict {
	case workflowWatchDone:
		return nil
	case workflowWatchFailed:
		return workflowWatchExit{code: 1}
	case workflowWatchPending:
		if once {
			return workflowWatchExit{code: 3}
		}
		return fmt.Errorf("workflow watch ended before the machine finished")
	default:
		return fmt.Errorf("workflow watch: unknown verdict %d", r.Verdict)
	}
}

func workflowWatchCLI(ctx context.Context, c *call) error {
	r, err := c.pollWorkflowWatch(ctx, c.args[0], nil, c.workflowOnce)
	return workflowWatchCLIResult(c.workflowOnce, r, err)
}

// waitWorkflowWatch follows one fixed request until it finishes or fails.
func (c *call) waitWorkflowWatch(ctx context.Context, id string, fixed *workflowWatchContext) error {
	r, err := c.pollWorkflowWatch(ctx, id, fixed, false)
	return workflowWatchCLIResult(false, r, err)
}
