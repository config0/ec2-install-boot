//go:build !stage1

package main

import "context"

func workflowCLI(action string) func(context.Context, *call) error {
	return func(ctx context.Context, c *call) error {
		return c.workflowCLI(ctx, action)
	}
}

func (c *call) workflowCLI(ctx context.Context, action string) error {
	plan, when, err := c.startWorkflow(ctx, action)
	if err != nil {
		return err
	}
	id := c.args[0]
	if c.workflowNoWait {
		c.say("Follow with ec2-install-boot workflow watch %s --bucket %s", id, c.bucket.name)
		return nil
	}
	watchCtx := &workflowWatchContext{
		RequestAt: when,
		GoalDisk:  plan.ExpectedGoalDisk,
		Repair:    plan.Repair,
	}
	return c.waitWorkflowWatch(ctx, id, watchCtx)
}
