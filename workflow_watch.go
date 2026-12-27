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

// workflowWatchProgress carries deadlines between polls. Identical observations do not move the clocks.
type workflowWatchProgress struct {
	activeDisk   int
	installSince time.Time
	lastHeard    time.Time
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

// Use server timestamps even on the first poll. A new watch --once process
// must see the same stalled request that a continuous watch would see.
func (p *workflowWatchProgress) observe(m machine, ssm time.Time, ctx workflowWatchContext, now time.Time) {
	for _, at := range []time.Time{ctx.RequestAt, m.files["status"], m.files[bootDisk1], m.files[bootDisk2]} {
		if at.After(p.lastHeard) {
			p.lastHeard = at
		}
	}
	// The old OS can keep pinging if a reboot never happened.
	working := m.status.word == runs && m.files["status"].After(ctx.RequestAt)
	if working && ssm.After(p.lastHeard) {
		p.lastHeard = ssm
	}
	disk := 0
	if !ctx.Repair {
		if filePresent(m.files, "disk1/install") {
			disk = 1
		} else if filePresent(m.files, "disk2/install") {
			disk = 2
		}
	}
	if disk == p.activeDisk {
		return
	}
	// S3 does not timestamp deletions. When watching live, seeing disk 1
	// finish starts a separate clock for disk 2. After a restart, use the
	// memory OS runs status from the start of the current install.
	if p.activeDisk != 0 {
		p.lastHeard = now
		p.installSince = now
	} else {
		p.installSince = ctx.RequestAt
		if working {
			if disk == 2 || now.Sub(ctx.RequestAt) <= lateInstall {
				p.installSince = m.files["status"]
			}
		}
	}
	p.activeDisk = disk
}

func (p *workflowWatchProgress) overdue(now time.Time) (string, bool) {
	if p.activeDisk != 0 && now.Sub(p.installSince) > lateInstall {
		return fmt.Sprintf("disk %d install has not finished in 15 minutes", p.activeDisk), true
	}
	if now.Sub(p.lastHeard) >= workflowWatchHearTimeout {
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
	prog.observe(m, ssm, ctx, now)
	if reason, yes := prog.overdue(now); yes {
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
