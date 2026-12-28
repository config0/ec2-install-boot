//go:build !stage1

package main

import (
	"context"
	"fmt"
)

func workflowAdviceCLI(ctx context.Context, c *call) error {
	machines, err := c.look(ctx, c.args)
	if err != nil {
		return err
	}
	m := machines[0]
	if !m.known {
		return fmt.Errorf("%s", unknownInstance(m.id))
	}
	op, err := c.operatorView(ctx, m)
	if err != nil {
		return err
	}
	c.sayWorkflowAdvice(ctx, m, op)
	return nil
}

func workflowRunsDescription(m machine, op operatorView) string {
	run := operatorRunningOS(m)
	if !run.Certain {
		if op.statusWord == "" {
			return "what runs is not known yet (status is missing or unreadable)"
		}
		return "current OS is uncertain; " + workflowLastStatusReport(op)
	}
	switch op.statusWord {
	case stays:
		if op.hold {
			return "the memory OS stays (hold)"
		}
		return "the memory OS stays"
	case runs:
		if op.disk1Install || op.disk2Install {
			return "the memory OS runs (install pending)"
		}
		return "the memory OS runs"
	case starts:
		return fmt.Sprintf("%s runs (%s)", op.currentBoot, op.runningImageLabel())
	default:
		return "what runs is not known yet (status is missing or unreadable)"
	}
}

func workflowLastStatusReport(op operatorView) string {
	switch op.statusWord {
	case stays:
		return fmt.Sprintf("last status is stays with BOOT=%s", op.currentBoot)
	case runs:
		if op.disk1Install || op.disk2Install {
			return fmt.Sprintf("last status is runs with BOOT=%s (install was pending)", op.currentBoot)
		}
		return fmt.Sprintf("last status is runs with BOOT=%s", op.currentBoot)
	case starts:
		label := op.runningImageLabel()
		if label != "" && label != diskImageUnknown {
			return fmt.Sprintf("last status is starts with BOOT=%s (%s)", op.currentBoot, label)
		}
		return fmt.Sprintf("last status is starts with BOOT=%s", op.currentBoot)
	default:
		return "last status is missing or unreadable"
	}
}

func (v operatorView) runningImageLabel() string {
	switch v.currentBoot {
	case "disk1":
		return v.disk1
	case "disk2":
		return v.disk2
	default:
		return diskImageUnknown
	}
}

func workflowDiskSummary(disk int, image string, attached bool) string {
	label := fmt.Sprintf("disk %d", disk)
	if !attached {
		return label + ": not attached"
	}
	switch image {
	case "":
		return label + ": empty (no installed OS)"
	case diskImageUnknown:
		return label + ": unknown (no status)"
	default:
		return label + ": " + image
	}
}

func (c *call) sayWorkflowAdvice(ctx context.Context, m machine, op operatorView) {
	if m.state == "running" {
		c.say("%s: %s", m.label(), workflowRunsDescription(m, op))
	} else {
		c.say("%s: EC2 state is %s", m.label(), m.state)
	}
	c.say("%s: %s", m.label(), workflowDiskSummary(1, op.disk1, true))
	second := disk2Attached(m.instance)
	c.say("%s: %s", m.label(), workflowDiskSummary(2, op.disk2, second))
	if op.hold {
		c.say("%s: hold is set", m.label())
	}
	if op.disk1Install {
		c.say("%s: disk 1 install is pending", m.label())
	}
	if op.disk2Install {
		c.say("%s: disk 2 install is pending", m.label())
	}
	if op.state != 0 && assignmentProblem(m) == "" {
		c.say("%s: next boot from S3: %s", m.label(), operatorCurrentNextSentence(m))
	}
	for _, problem := range op.errs {
		c.say("%s: %s", m.label(), problem)
	}
	if why := workflowMustBeRunning(m); why != "" {
		c.say("%s: %s", m.label(), why)
		return
	}
	if c.blind(m) != "" {
		return
	}

	id := m.id
	if why := workflowMembershipProblem(m); why != "" {
		c.say("%s: %s", m.label(), why)
		c.say("To reach the memory OS, run ec2-install-boot workflow repair %s", id)
		return
	}
	if op.statusWord == "" {
		c.say("Check the instance before selecting a disk. Run ec2-install-boot instance show %s", id)
		c.say("To reach the memory OS, run ec2-install-boot workflow repair %s", id)
		return
	}
	c.say("%s: commands that make sense now", m.label())
	if op.state != 0 && (op.sync == "needs a reboot" || op.statusWord == runs) {
		if _, ok := inferWorkflowWatch(m.files); ok {
			c.say("  ec2-install-boot workflow watch %s", id)
		}
	}
	// Ask the same planners as the write commands. List a command that
	// requires confirmation without adding --yes on the operator's behalf.
	add := func(cmd string, plan workflowPlan) {
		if plan.Refusal == "" || len(plan.ConfirmReasons) != 0 {
			c.say("  %s", cmd)
		}
	}
	if op.hold || operatorInstallPending(m) && op.statusWord == stays {
		add(fmt.Sprintf("ec2-install-boot workflow resume %s", id), planWorkflowResume(ctx, m, false, c.evaluateOperator))
	}
	for disk := 0; disk <= 2; disk++ {
		if disk == 2 && !second {
			continue
		}
		cmd := fmt.Sprintf("ec2-install-boot workflow boot %s --disk %d", id, disk)
		add(cmd, planWorkflowBoot(ctx, m, workflowBootInput{Disk: disk}, c.evaluateOperator))
	}
	add(fmt.Sprintf("ec2-install-boot workflow setup %s", id), planWorkflowSetup(ctx, m, workflowSetupInput{}, c.evaluateOperator))
	for disk := 1; disk <= 2; disk++ {
		if disk == 2 && !second {
			continue
		}
		add(workflowDeployAdvice(id, disk), planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: disk}, c.evaluateOperator))
	}
	c.say("  ec2-install-boot workflow repair %s", id)
}

func sayWorkflowRepairFollowUp(c *call, id string) {
	c.say("Connect with aws ssm start-session --target %s", id)
	c.say("Check the labels and filesystem types with lsblk -o NAME,LABEL,FSTYPE")
	c.say("To inspect an ext4 OS disk, choose DISK1 or DISK2. For example, to inspect DISK1 run")
	c.say("  sudo mkdir -p /mnt/inspect")
	c.say("  sudo mount -t ext4 -o ro,noload -L DISK1 /mnt/inspect")
	c.say("  sudo umount /mnt/inspect")
	c.say("Only for a verified assignment after preparation, choose one command to clear hold. Use 1 or 2 for N after checking the disk.")
	c.say("  Boot an installed OS with ec2-install-boot workflow boot %s --disk N", id)
	c.say("  Wipe and reinstall the selected disk with ec2-install-boot workflow deploy %s --disk N", id)
	c.say("  Follow the existing S3 request with ec2-install-boot workflow resume %s", id)
}
