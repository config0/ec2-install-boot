//go:build !stage1

package main

import (
	"fmt"
	"maps"
	"slices"
	"time"
)

// workflowWatchHearTimeout is how long the utility waits with no change before it fails (section 11).
const workflowWatchHearTimeout = 10 * time.Minute

// workflowWatchVerdict is whether one poll of workflow watch is still waiting, finished, or failed.
type workflowWatchVerdict int

const (
	workflowWatchPending workflowWatchVerdict = iota
	workflowWatchDone
	workflowWatchFailed
)

// workflowWatchResult is one reusable outcome of workflow watch for the CLI and for --once exits later.
type workflowWatchResult struct {
	Verdict workflowWatchVerdict
	Reason  string
	Log     []string
	NextCmd string
}

// workflowWatchContext is the request the operator started, or what standalone watch inferred from S3.
type workflowWatchContext struct {
	RequestAt time.Time
	GoalDisk  int  // 0 memory OS, 1 or 2 installed OS
	Repair    bool // hold-only repair: memory OS counts as done even with install markers
}

// workflowWatchProgress holds the no-progress clock between polls. Identical observations do not move it.
type workflowWatchProgress struct {
	lastHeard time.Time
}

// inferWorkflowWatch infers goal and request time from S3 only, without definitions (section 11).
// ok is false when no request time can be chosen.
func inferWorkflowWatch(files map[string]time.Time) (workflowWatchContext, bool) {
	if t, ok := files["hold"]; ok && !t.IsZero() {
		return workflowWatchContext{RequestAt: t, GoalDisk: 0, Repair: true}, true
	}
	if _, errs, _ := classifyRequest(slices.Collect(maps.Keys(files))); len(errs) != 0 {
		return workflowWatchContext{}, false
	}
	req := operatorRequestFromFiles(files)
	when, ok := workflowBootRequestTime(files, req)
	if !ok {
		return workflowWatchContext{}, false
	}
	return workflowWatchContext{RequestAt: when, GoalDisk: req.goalDisk(), Repair: false}, true
}

func workflowBootRequestTime(files map[string]time.Time, req operatorRequest) (time.Time, bool) {
	key := bootMark(req.boot)
	if t, ok := files[key]; ok && !t.IsZero() {
		return t, true
	}
	if req.boot != 0 {
		return time.Time{}, false
	}
	var best time.Time
	for _, k := range []string{"disk1/install", "disk2/install", "disk1/nextboot", "disk2/nextboot"} {
		if t, ok := files[k]; ok && t.After(best) {
			best = t
		}
	}
	if best.IsZero() {
		return time.Time{}, false
	}
	return best, true
}

// workflowWatchEffectiveOSBoot is when boot/ names the fixed goal OS after the operator request (section 11).
func workflowWatchEffectiveOSBoot(ctx workflowWatchContext, m machine) (time.Time, bool) {
	if ctx.GoalDisk <= 0 {
		return time.Time{}, false
	}
	key := bootMark(ctx.GoalDisk)
	t, ok := m.files[key]
	return t, ok && !t.IsZero() && t.After(ctx.RequestAt)
}

// workflowWatchInstallActive is when the memory OS is still installing; only then may SSM extend the clock.
func workflowWatchInstallActive(m machine, ctx workflowWatchContext) bool {
	if ctx.Repair {
		return false
	}
	if workflowWatchInstallDisk(m, ctx) != 0 {
		return true
	}
	return ctx.GoalDisk == 0 && m.status.word == runs && m.files["status"].After(ctx.RequestAt)
}

// workflowWatchInstallDisk is which disk install marker is active (disk 1 wins when both are present).
func workflowWatchInstallDisk(m machine, ctx workflowWatchContext) int {
	if ctx.Repair {
		return 0
	}
	if filePresent(m.files, "disk1/install") {
		return 1
	}
	if filePresent(m.files, "disk2/install") {
		return 2
	}
	return 0
}

// workflowWatchRunsPhaseStart is the RFC3339 time on a "runs" status when it marks the start of the
// current install phase. The memory OS keeps it across retries (sections 7, 8).
func workflowWatchRunsPhaseStart(m machine, requestAt time.Time) (time.Time, bool) {
	if m.status.word != runs {
		return time.Time{}, false
	}
	bodyAt, err := time.Parse(time.RFC3339, m.status.time)
	if err != nil {
		return time.Time{}, false
	}
	statusAt := m.files["status"]
	if !bodyAt.After(requestAt) || bodyAt.After(statusAt) {
		return time.Time{}, false
	}
	return bodyAt, true
}

// workflowWatchInstallOrigin is when the 15 minute install clock starts for disk N (sections 7, 8, 11).
// Disk 1 is always the operator request. Disk 2 uses the stable runs phase start when present.
func workflowWatchInstallOrigin(m machine, ctx workflowWatchContext, disk int) time.Time {
	switch disk {
	case 1:
		return ctx.RequestAt
	case 2:
		if t, ok := workflowWatchRunsPhaseStart(m, ctx.RequestAt); ok {
			return t
		}
		return ctx.RequestAt
	default:
		return time.Time{}
	}
}

func workflowWatchInstallOverdue(m machine, ctx workflowWatchContext, now time.Time) (string, bool) {
	disk := workflowWatchInstallDisk(m, ctx)
	if disk == 0 {
		return "", false
	}
	since := workflowWatchInstallOrigin(m, ctx, disk)
	if now.Sub(since) > lateInstall {
		return fmt.Sprintf("disk %d install has not finished in 15 minutes", disk), true
	}
	return "", false
}

// Use server timestamps even on the first poll. A new watch --once process
// must see the same stalled request that a continuous watch would see.
func (p *workflowWatchProgress) observe(m machine, ssm time.Time, ctx workflowWatchContext) {
	for _, at := range []time.Time{ctx.RequestAt, m.files["status"], m.files[bootDisk1], m.files[bootDisk2]} {
		if at.After(p.lastHeard) {
			p.lastHeard = at
		}
	}
	if workflowWatchInstallActive(m, ctx) && ssm.After(p.lastHeard) {
		p.lastHeard = ssm
	}
	if boot, ok := workflowWatchEffectiveOSBoot(ctx, m); ok && !workflowWatchInstallActive(m, ctx) && boot.Before(p.lastHeard) {
		p.lastHeard = boot
	}
}

func workflowWatchHearSince(p *workflowWatchProgress, ctx workflowWatchContext, m machine) time.Time {
	since := p.lastHeard
	if boot, ok := workflowWatchEffectiveOSBoot(ctx, m); ok && !workflowWatchInstallActive(m, ctx) {
		since = boot
		if t := m.files["status"]; t.After(since) {
			since = t
		}
	}
	return since
}

func (p *workflowWatchProgress) hearOverdue(now time.Time, ctx workflowWatchContext, m machine) (string, bool) {
	if now.Sub(workflowWatchHearSince(p, ctx, m)) >= workflowWatchHearTimeout {
		return "nothing heard for 10 minutes", true
	}
	return "", false
}

// evaluateWorkflowWatch decides pending, done, or failed from one observed machine, SSM last ping,
// the request from startWorkflow (or inferWorkflowWatch), carried progress, and now for tests.
func evaluateWorkflowWatch(id string, m machine, ssm time.Time, ctx workflowWatchContext, prog *workflowWatchProgress, now time.Time) workflowWatchResult {
	if prog == nil {
		prog = &workflowWatchProgress{}
	}
	statusAt := m.files["status"]
	if statusAt.After(ctx.RequestAt) {
		if m.status.word == stays {
			if ctx.GoalDisk > 0 {
				return workflowWatchFail(id, m, fmt.Sprintf("the memory OS stayed, but the goal was OS disk %d", ctx.GoalDisk))
			}
			if !ctx.Repair && operatorInstallPending(m) {
				return workflowWatchFail(id, m, "the memory OS stopped with an install still pending")
			}
		}
		if workflowWatchStatusMatchesGoal(m, ctx) && (ctx.Repair || !operatorInstallPending(m)) && ssm.After(statusAt) {
			return workflowWatchResult{Verdict: workflowWatchDone}
		}
	}
	prog.observe(m, ssm, ctx)
	if reason, yes := workflowWatchInstallOverdue(m, ctx, now); yes {
		return workflowWatchFail(id, m, reason)
	}
	if reason, yes := prog.hearOverdue(now, ctx, m); yes {
		return workflowWatchFail(id, m, reason)
	}
	return workflowWatchResult{Verdict: workflowWatchPending}
}

func workflowWatchStatusMatchesGoal(m machine, ctx workflowWatchContext) bool {
	switch ctx.GoalDisk {
	case 0:
		return m.status.word == stays
	case 1:
		return m.status.word == starts && m.status.boot == "disk1"
	case 2:
		return m.status.word == starts && m.status.boot == "disk2"
	default:
		return false
	}
}

func workflowWatchFail(id string, m machine, reason string) workflowWatchResult {
	log := append([]string{}, m.status.lines...)
	return workflowWatchResult{
		Verdict: workflowWatchFailed,
		Reason:  reason,
		Log:     log,
		NextCmd: workflowWatchNextCommand(id, m),
	}
}

func workflowWatchNextCommand(id string, m machine) string {
	if filePresent(m.files, "hold") || operatorInstallPending(m) {
		return fmt.Sprintf("ec2-install-boot instance show %s", id)
	}
	return fmt.Sprintf("ec2-install-boot workflow repair %s", id)
}
