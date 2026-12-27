//go:build !stage1

package main

import (
	"context"
	"fmt"
	"strings"
)

// workflowSetupInput is what the operator passes to workflow setup.
type workflowSetupInput struct {
	Yes bool
}

// workflowBootInput is what the operator passes to workflow boot.
type workflowBootInput struct {
	Disk int
	Yes  bool
}

// workflowPlan is the outcome of planning setup or boot before any S3 write or reboot.
type workflowPlan struct {
	Request          operatorRequest
	ExpectedGoalDisk int // 0 memory OS, 1 or 2 installed OS when the workflow succeeds
	ConfirmReasons   []string
	Messages         []string
	Refusal          string
}

// workflowRequestValidator runs section 2 checks on the machine after the planned request.
type workflowRequestValidator func(ctx context.Context, preview machine) (state int, errs, warns []string, err error)

func attachedOSInstallMask(i instance) int {
	mask := 1
	if disk2Attached(i) {
		mask |= 2
	}
	return mask
}

func diskKnownEmpty(m machine, disk int) bool {
	if m.status.word == "" {
		return false
	}
	return installedDiskImage(m, disk) == ""
}

func diskHasInstalledOS(m machine, disk int) bool {
	img := installedDiskImage(m, disk)
	return img != "" && img != diskImageUnknown
}

func memoryOSInstallRunning(m machine) bool {
	return m.status.word == runs && operatorInstallPending(m)
}

func workflowDeployAdvice(id string, disk int) string {
	return fmt.Sprintf("ec2-install-boot workflow deploy %s --disk %d", id, disk)
}

func workflowMustBeRunning(m machine) string {
	if !m.known {
		return unknownInstance(m.id)
	}
	if m.state != "running" {
		return fmt.Sprintf("it is %s. Start it: aws ec2 start-instances --instance-ids %s", m.state, m.id)
	}
	return ""
}

func workflowInterruptInstallReason(m machine, req operatorRequest) string {
	if !memoryOSInstallRunning(m) {
		return ""
	}
	if req.boot == 0 && req.install == 0 {
		return ""
	}
	return "the memory OS is installing and this request stops that install"
}

func setupWipeConfirmReasons(m machine, mask int) []string {
	var reasons []string
	run := m.runningOSDisk()
	for _, disk := range []int{1, 2} {
		if mask&(1<<(disk-1)) == 0 {
			continue
		}
		if diskHasInstalledOS(m, disk) {
			reasons = append(reasons, fmt.Sprintf("disk %d has %s", disk, installedDiskImage(m, disk)))
		}
		if run == disk {
			reasons = append(reasons, fmt.Sprintf("disk %d runs now, and the install wipes it", disk))
		}
	}
	return reasons
}

// Check the proposed replacement, even when the current request is held or invalid.
func planReplacement(ctx context.Context, m machine, req operatorRequest, goal int, validate workflowRequestValidator) workflowPlan {
	state, errs, warns, err := validate(ctx, previewOperatorRequest(m, req))
	if err != nil {
		return workflowPlan{Refusal: err.Error()}
	}
	plan := workflowPlan{Request: req, ExpectedGoalDisk: goal, Messages: warns}
	if state == 0 || len(errs) > 0 {
		plan.Refusal = operatorRequestRefused(m.id, errs).Error()
	}
	return plan
}

func (plan *workflowPlan) confirm(m machine, yes bool) {
	if reason := workflowInterruptInstallReason(m, plan.Request); reason != "" {
		plan.ConfirmReasons = append(plan.ConfirmReasons, reason)
	}
	if len(plan.ConfirmReasons) > 0 && !yes {
		plan.Refusal = fmt.Sprintf("confirmation needed: %s", strings.Join(plan.ConfirmReasons, "; "))
	}
}

// planWorkflowSetup plans install on every attached OS disk, then boot disk 1 (section 11).
func planWorkflowSetup(ctx context.Context, m machine, in workflowSetupInput, validate workflowRequestValidator) workflowPlan {
	if why := workflowMustBeRunning(m); why != "" {
		return workflowPlan{Refusal: why}
	}
	mask := attachedOSInstallMask(m.instance)
	req := operatorRequest{boot: 0, install: mask, nextboot: 1}
	plan := planReplacement(ctx, m, req, 1, validate)
	if plan.Refusal != "" {
		return plan
	}
	if mask == 1 {
		plan.Messages = append(plan.Messages, "disk 2 is not attached. Setup installs disk 1 only")
	}
	plan.ConfirmReasons = setupWipeConfirmReasons(m, mask)
	plan.confirm(m, in.Yes)
	return plan
}

// planWorkflowBoot plans boot of disk 0, 1, or 2 with no install (section 11).
func planWorkflowBoot(ctx context.Context, m machine, in workflowBootInput, validate workflowRequestValidator) workflowPlan {
	if in.Disk < 0 || in.Disk > 2 {
		return workflowPlan{Refusal: fmt.Sprintf("disk must be 0, 1, or 2, not %d", in.Disk)}
	}
	if why := workflowMustBeRunning(m); why != "" {
		return workflowPlan{Refusal: why}
	}
	if in.Disk == 2 && !disk2Attached(m.instance) {
		return workflowPlan{Refusal: "disk 2 is not attached. Attach a volume at /dev/sdc or /dev/xvdc, then run " + workflowDeployAdvice(m.id, 2)}
	}
	req := operatorRequest{boot: in.Disk}
	if in.Disk >= 1 && diskKnownEmpty(m, in.Disk) {
		return workflowPlan{Refusal: fmt.Sprintf("disk %d has no installed OS. %s", in.Disk, workflowDeployAdvice(m.id, in.Disk))}
	}
	plan := planReplacement(ctx, m, req, in.Disk, validate)
	if plan.Refusal == "" {
		plan.confirm(m, in.Yes)
	}
	return plan
}
