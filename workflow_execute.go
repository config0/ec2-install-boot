//go:build !stage1

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

func verifiedWorkflowRequestTime(m machine, req operatorRequest, repair bool) (time.Time, error) {
	key := "hold"
	if !repair {
		key = bootMark(req.boot)
	}
	ts, ok := m.files[key]
	if !ok {
		return time.Time{}, fmt.Errorf("%s is missing after verification", key)
	}
	if ts.IsZero() {
		return time.Time{}, fmt.Errorf("%s has no timestamp after verification", key)
	}
	return ts, nil
}

// writeWorkflowHoldVerify writes or refreshes hold and checks it with a fresh list. Broken settings under hold
// are reported but do not fail the write.
func (c *call) writeWorkflowHoldVerify(ctx context.Context, m machine) (time.Time, error) {
	token, err := c.writeHold(ctx, m.id, "hold", m.holdVersion)
	if err != nil {
		return time.Time{}, err
	}
	fresh := c.fresh()
	entries, err := fresh.list(ctx, instanceFile(m.id, ""))
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: could not verify hold after write, so do not reboot: %w", m.id, err)
	}
	files := folders(entries)[m.id]
	when, err := verifiedWorkflowRequestTime(machine{files: files}, operatorRequest{}, true)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: %w, so do not reboot. Run ec2-install-boot instance show %s", m.id, err, m.id)
	}
	held, err := fresh.machineOf(ctx, m.id, m.instance, m.known, files)
	if err == nil {
		_, errs, warns, err := fresh.evaluateOperator(ctx, held)
		for _, w := range append(warns, errs...) {
			c.say("%s: warning: %s", m.label(), w)
		}
		if err != nil {
			c.say("%s: warning: could not check the request under hold: %v", m.label(), err)
		}
	} else {
		c.say("%s: warning: could not check hold after write: %v", m.label(), err)
	}
	return when, c.verifyWrittenHold(ctx, m.id, token)
}

// executeWorkflowPlan writes one planned workflow for one machine, verifies S3, and reboots through EC2 once.
// The caller has already planned, checked images and printed the preview. It returns the LastModified time of
// the verified boot marker or hold, which is the request timestamp for watching.
func (c *call) executeWorkflowPlan(ctx context.Context, m machine, plan workflowPlan, prep workflowDefinitionPrep) (time.Time, error) {
	var zero time.Time
	if plan.Refusal != "" {
		return zero, errors.New(plan.Refusal)
	}
	if len(plan.ConfirmReasons) > 0 && !c.yes {
		return zero, fmt.Errorf("confirmation needed: %s", strings.Join(plan.ConfirmReasons, "; "))
	}
	if why := workflowMustBeRunning(m); why != "" {
		return zero, errors.New(why)
	}
	if why := c.blind(m); why != "" {
		return zero, errors.New(why)
	}
	if !plan.Repair {
		if why := workflowMembershipProblem(m); why != "" {
			return zero, fmt.Errorf("%s: %s", m.id, why)
		}
	}
	// Repair skips the settings snapshot. Read only hold before checking reboot permission.
	if plan.Repair && m.files == nil {
		old, err := c.readHold(ctx, m.id)
		if err != nil {
			return zero, err
		}
		m.holdVersion = old
	}
	if err := c.account.reboot(ctx, true, m.id); err != nil {
		return zero, fmt.Errorf("nothing was written: %w", err)
	}
	var when time.Time
	var err error
	if plan.Repair {
		when, err = c.writeWorkflowHoldVerify(ctx, m)
	} else {
		if len(prep.writes) != 0 {
			if _, err := c.recheckAssignment(ctx, m); err != nil {
				return zero, err
			}
			if err := c.verifyHold(ctx, m.id, m.holdVersion); err != nil {
				return zero, err
			}
		}
		if err := c.writeWorkflowDefinition(ctx, prep); err != nil {
			return zero, err
		}
		out, writeErr := c.writeOperatorRequest(ctx, m, plan.Request)
		if writeErr != nil {
			if len(prep.writes) != 0 {
				return zero, fmt.Errorf("%s: disk settings already changed, but the boot request failed: %w", m.id, writeErr)
			}
			return zero, writeErr
		}
		when, err = verifiedWorkflowRequestTime(out, plan.Request, false)
	}
	if err != nil {
		return zero, err
	}
	if !plan.Repair {
		if err := c.verifyHold(ctx, m.id, object{}); err != nil {
			return zero, err
		}
	}
	if err := c.account.reboot(ctx, false, m.id); err != nil {
		return zero, fmt.Errorf("%s: the request is already in S3, but EC2 did not confirm the reboot. Run ec2-install-boot instance show %s before retrying: %w", m.id, m.id, err)
	}
	return when, nil
}
