//go:build !stage1

package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Repair must work even when the settings and status in S3 cannot be read.
func (a *account) workflowMachine(ctx context.Context, id string, repair bool) (machine, error) {
	if !repair {
		machines, err := a.look(ctx, []string{id})
		if err != nil {
			return machine{}, err
		}
		return machines[0], nil
	}
	known, err := a.instances(ctx, "instance-id", id)
	if err != nil {
		return machine{}, err
	}
	i, ok := known[id]
	return machine{id: id, instance: i, known: ok}, nil
}

// Use the same snapshot for validation, image checks and conditional writes.
func (c *call) planWorkflowAction(ctx context.Context, action string, m machine) (workflowPlan, workflowDefinitionPrep, *account, error) {
	var prep workflowDefinitionPrep
	var plan workflowPlan
	preview := c.account
	if why := workflowMustBeRunning(m); why != "" {
		return workflowPlan{Refusal: why}, prep, preview, nil
	}
	if action != "repair" {
		if why := assignmentProblem(m); why != "" {
			return workflowPlan{Refusal: why}, prep, preview, nil
		}
	}
	if action == "resume" {
		if why := prepareIdleProblem(m); why != "" {
			return workflowPlan{Refusal: why}, prep, preview, nil
		}
	}
	switch action {
	case "setup", "deploy":
		mask := attachedOSInstallMask(m.instance)
		if action == "deploy" {
			disk, why := resolveDeployInstallDisk(m, c.disk)
			if why != "" {
				return workflowPlan{Refusal: why}, prep, preview, nil
			}
			mask = 1 << (disk - 1)
		}
		if c.definition != "" {
			var err error
			preview, prep, err = c.workflowDefinitionPreviewAccount(ctx, m, mask, c.definition)
			if err != nil {
				return plan, prep, nil, err
			}
		}
		if action == "setup" {
			plan = planWorkflowSetup(ctx, m, workflowSetupInput{Yes: c.yes}, preview.evaluateOperator)
		} else {
			plan = planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: c.disk, Boot: c.installNextboot, Yes: c.yes}, preview.evaluateOperator)
		}
	case "boot":
		plan = planWorkflowBoot(ctx, m, workflowBootInput{Disk: c.disk, Yes: c.yes}, c.evaluateOperator)
	case "repair":
		plan = planWorkflowRepair(m)
	case "resume":
		plan = planWorkflowResume(ctx, m, c.yes, c.evaluateOperator)
	default:
		return plan, prep, nil, fmt.Errorf("unknown workflow action %q", action)
	}
	return plan, prep, preview, nil
}

func (c *call) sayWorkflowPreview(m machine, plan workflowPlan, prep workflowDefinitionPrep) {
	if plan.Repair {
		c.say("%s: writes hold and reboots once", m.label())
		return
	}
	c.say("%s: planned request: %s", m.label(), bootMark(plan.Request.boot))
	if plan.Request.install != 0 {
		c.say("%s: %s", m.label(), installNextSentence(plan.Request))
	} else if plan.Request.boot != 0 {
		c.say("%s: boot disk %d (%s)", m.label(), plan.Request.boot, installedDiskImage(m, plan.Request.boot))
	}
	for _, msg := range plan.Messages {
		c.say("%s: %s", m.label(), msg)
	}
	for _, msg := range prep.messages {
		c.say("%s: %s", m.label(), msg)
	}
}

func (c *call) checkWorkflowInstallImages(ctx context.Context, m machine, plan *workflowPlan) error {
	if plan.Repair || plan.Request.install == 0 {
		return nil
	}
	var refused []string
	refuse := func(why string) { refused = append(refused, m.label()+": "+why) }
	previewM := previewOperatorRequest(m, plan.Request)
	if err := c.checkSelectedInstallDisks(ctx, previewM, &plan.Request, refuse); err != nil {
		return fmt.Errorf("nothing was written: %w", err)
	}
	if refused != nil {
		return refusal{msg: "nothing was written:\n" + strings.Join(refused, "\n")}
	}
	return nil
}

func workflowConfirmRefusal(ctx context.Context, c *call, action string, m machine, plan workflowPlan) error {
	bound := plan.ConfirmReasons
	if c.page != nil {
		c.page.replaces(plan.Request)
		bound = append(slices.Clone(bound), c.page.String())
	}
	confirmation, err := c.actionConfirmation(ctx, "workflow "+action, []operatorRequest{plan.Request}, []machine{m}, bound)
	if err != nil {
		return err
	}
	if len(plan.ConfirmReasons) == 0 {
		return nil
	}
	if c.yes {
		return nil
	}
	msg := fmt.Sprintf("nothing was written:\nconfirmation needed: %s", strings.Join(plan.ConfirmReasons, "; "))
	if c.typed != "" {
		msg = fmt.Sprintf("%s\nTo go on: %s --yes", msg, c.typed)
	}
	return refusal{yes: true, confirmation: confirmation, preview: c.page, msg: msg}
}

func workflowHardRefusal(m machine, plan workflowPlan) error {
	if plan.validationErr != nil {
		return fmt.Errorf("nothing was written:\n%s: %w", m.label(), plan.validationErr)
	}
	if plan.Refusal == "" {
		return nil
	}
	if len(plan.ConfirmReasons) > 0 {
		return nil
	}
	return refusal{msg: "nothing was written:\n" + m.label() + ": " + plan.Refusal}
}

func (c *call) previewWorkflowBeforeExecute(ctx context.Context, action string, m machine, plan *workflowPlan, prep workflowDefinitionPrep, preview *account) error {
	if err := workflowHardRefusal(m, *plan); err != nil {
		return err
	}
	c.sayWorkflowPreview(m, *plan, prep)
	chk := *c
	chk.account = preview
	if err := chk.checkWorkflowInstallImages(ctx, m, plan); err != nil {
		return err
	}
	return workflowConfirmRefusal(ctx, &chk, action, m, *plan)
}

// startWorkflow plans one workflow for one instance id in c.args, prints the plan, and runs it on the live bucket.
func (c *call) startWorkflow(ctx context.Context, action string) (workflowPlan, time.Time, error) {
	var zero time.Time
	if len(c.args) != 1 || !validID.MatchString(c.args[0]) {
		return workflowPlan{}, zero, errors.New("workflow takes one instance id")
	}
	m, err := c.workflowMachine(ctx, c.args[0], action == "repair")
	if err != nil {
		return workflowPlan{}, zero, err
	}
	return c.startWorkflowOn(ctx, action, m)
}

// startWorkflowOn checks, plans and confirms from one picture of the machine, m.
func (c *call) startWorkflowOn(ctx context.Context, action string, m machine) (workflowPlan, time.Time, error) {
	var zero time.Time
	plan, prep, preview, err := c.planWorkflowAction(ctx, action, m)
	if err != nil {
		return plan, zero, err
	}
	if c.ask != "" && (plan.Refusal == "" || len(plan.ConfirmReasons) != 0) {
		plan.ConfirmReasons = append([]string{c.ask}, plan.ConfirmReasons...)
	}
	if err := c.previewWorkflowBeforeExecute(ctx, action, m, &plan, prep, preview); err != nil {
		return plan, zero, err
	}
	when, err := c.executeWorkflowPlan(ctx, m, plan, prep)
	return plan, when, err
}
