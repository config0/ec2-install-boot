//go:build !stage1

package main

import (
	"context"
	"fmt"
	"strings"
	"time"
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

// workflowDeployInput is what the operator passes to workflow deploy. Zero Disk or Boot means omitted.
type workflowDeployInput struct {
	Disk int
	Boot int
	Yes  bool
}

// workflowPlan is the outcome of planning a workflow before any S3 write or reboot.
type workflowPlan struct {
	Request          operatorRequest
	ExpectedGoalDisk int  // 0 memory OS, 1 or 2 installed OS when the workflow succeeds
	Repair           bool // workflow repair writes hold only; distinct from boot disk 0
	ConfirmReasons   []string
	Messages         []string
	Refusal          string
	validationErr    error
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

func workflowDisk2AttachAdvice(id string) string {
	return fmt.Sprintf("aws ec2 create-volume --availability-zone AVAILABILITY_ZONE --size SIZE_GB\n"+
		"aws ec2 attach-volume --volume-id vol-XXXXXXXX --instance-id %s --device /dev/sdc", id)
}

func deployImplicitRefusal(id string) string {
	return fmt.Sprintf("pick a disk: %s or %s", workflowDeployAdvice(id, 1), workflowDeployAdvice(id, 2))
}

func resolveDeployInstallDisk(m machine, explicit int) (disk int, refusal string) {
	if explicit != 0 {
		if explicit < 1 || explicit > 2 {
			return 0, fmt.Sprintf("disk must be 1 or 2, not %d", explicit)
		}
		return explicit, ""
	}
	if !disk2Attached(m.instance) {
		return 1, ""
	}
	run := operatorRunningOS(m)
	if !run.Certain || run.Disk == 0 {
		return 0, deployImplicitRefusal(m.id)
	}
	if run.Disk == 1 {
		return 2, ""
	}
	return 1, ""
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
	reasons := operatorInstallWipeCautions(m, mask, 1)
	// The running OS check above already distinguishes a fresh machine
	// without a report from one with unreadable status or a pending boot.
	if m.status.word == "" {
		return reasons
	}
	for _, disk := range []int{1, 2} {
		if mask&(1<<(disk-1)) == 0 {
			continue
		}
		if diskHasInstalledOS(m, disk) {
			reasons = appendUnique(reasons, fmt.Sprintf("disk %d has %s", disk, installedDiskImage(m, disk)))
			continue
		}
		// The memory OS skips disk 0 under hold. A blank image cannot
		// establish emptiness there or contradict a selected OS disk.
		if !diskKnownEmpty(m, disk) || filePresent(m.files, "hold") || filePresent(m.files, bootMark(disk)) {
			reasons = appendUnique(reasons, fmt.Sprintf("disk %d contents are unknown", disk))
		}
	}
	return reasons
}

// Check the proposed replacement, even when the current request is held or invalid.
func planReplacement(ctx context.Context, m machine, req operatorRequest, goal int, validate workflowRequestValidator) workflowPlan {
	state, errs, warns, err := validate(ctx, previewOperatorRequest(m, req))
	if err != nil {
		return workflowPlan{Refusal: err.Error(), validationErr: err}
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

// planWorkflowDeploy plans install on one OS disk, then boot nextboot disk (section 11).
func planWorkflowDeploy(ctx context.Context, m machine, in workflowDeployInput, validate workflowRequestValidator) workflowPlan {
	if why := workflowMustBeRunning(m); why != "" {
		return workflowPlan{Refusal: why}
	}
	installDisk, refusal := resolveDeployInstallDisk(m, in.Disk)
	if refusal != "" {
		return workflowPlan{Refusal: refusal}
	}
	if installDisk == 2 && !disk2Attached(m.instance) {
		return workflowPlan{Refusal: "disk 2 is not attached. Use the same availability zone as the instance and the new volume ID.\n" + workflowDisk2AttachAdvice(m.id) +
			"\nthen run " + workflowDeployAdvice(m.id, 2)}
	}
	nextboot := installDisk
	if in.Boot != 0 {
		if in.Boot < 1 || in.Boot > 2 {
			return workflowPlan{Refusal: fmt.Sprintf("boot must be 1 or 2, not %d", in.Boot)}
		}
		nextboot = in.Boot
	}
	req := operatorRequest{boot: 0, install: 1 << (installDisk - 1), nextboot: nextboot}
	plan := planReplacement(ctx, m, req, nextboot, validate)
	if plan.Refusal != "" {
		return plan
	}
	plan.ConfirmReasons = operatorInstallWipeCautions(m, 1<<(installDisk-1), nextboot)
	plan.confirm(m, in.Yes)
	return plan
}

// operatorRequestFromFiles translates a request only after the validator has accepted it without hold.
func operatorRequestFromFiles(files map[string]time.Time) operatorRequest {
	var req operatorRequest
	switch {
	case filePresent(files, bootDisk2):
		req.boot = 2
	case filePresent(files, bootDisk1):
		req.boot = 1
	default:
		req.boot = 0
	}
	if filePresent(files, "disk1/install") {
		req.install |= 1
	}
	if filePresent(files, "disk2/install") {
		req.install |= 2
	}
	if filePresent(files, "disk1/nextboot") {
		req.nextboot = 1
	}
	if filePresent(files, "disk2/nextboot") {
		req.nextboot = 2
	}
	return req
}

func (req operatorRequest) goalDisk() int {
	if req.install != 0 {
		return req.nextboot
	}
	return req.boot
}

func resumePendingInstallReason(req operatorRequest) string {
	if req.install == 0 {
		return ""
	}
	var disks []string
	for _, disk := range []int{1, 2} {
		if req.install&(1<<(disk-1)) != 0 {
			disks = append(disks, fmt.Sprintf("disk %d", disk))
		}
	}
	return fmt.Sprintf("a pending install would wipe %s at the next boot", strings.Join(disks, " and "))
}

// planWorkflowRepair plans hold on a running machine (section 11). It is never refused except when
// the instance is not running, never asks for confirmation, and leaves other S3 markers as they are.
func planWorkflowRepair(m machine) workflowPlan {
	if why := workflowMustBeRunning(m); why != "" {
		return workflowPlan{Refusal: why}
	}
	return workflowPlan{Repair: true, ExpectedGoalDisk: 0}
}

// planWorkflowResume removes hold if present and plans what the other files already ask (section 11).
func planWorkflowResume(ctx context.Context, m machine, yes bool, validate workflowRequestValidator) workflowPlan {
	if why := workflowMustBeRunning(m); why != "" {
		return workflowPlan{Refusal: why}
	}
	preview := afterClearHold(m, true)
	state, errs, warns, err := validate(ctx, preview)
	if err != nil {
		return workflowPlan{Refusal: err.Error(), validationErr: err}
	}
	plan := workflowPlan{Messages: warns}
	if state == 0 || len(errs) > 0 {
		plan.Refusal = operatorRequestRefused(m.id, errs).Error()
		return plan
	}
	req := operatorRequestFromFiles(preview.files)
	req.keep = true
	plan.Request = req
	plan.ExpectedGoalDisk = req.goalDisk()
	if reason := resumePendingInstallReason(req); reason != "" {
		plan.ConfirmReasons = append(plan.ConfirmReasons, reason)
	}
	if len(plan.ConfirmReasons) > 0 && !yes {
		plan.Refusal = fmt.Sprintf("confirmation needed: %s", strings.Join(plan.ConfirmReasons, "; "))
	}
	return plan
}
