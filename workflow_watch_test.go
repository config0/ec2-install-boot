//go:build !stage1

package main

import (
	"maps"
	"strings"
	"testing"
	"time"
)

func mustUTC(y int, m time.Month, d, h, min int) time.Time {
	return time.Date(y, m, d, h, min, 0, 0, time.UTC)
}

func watchMachine(t *testing.T, body string, files map[string]time.Time) machine {
	t.Helper()
	m := testMachineRunning(t)
	m.files = files
	if body != "" {
		m = withStatus(m, body)
	}
	return m
}

// evaluateWorkflowWatchContinuous polls from the request time through now, as a long-running watch would.
// SSM pings advance with each tick so the 10 minute hear rule does not mask install deadlines.
func evaluateWorkflowWatchContinuous(id string, m machine, ctx workflowWatchContext, now time.Time) workflowWatchResult {
	prog := &workflowWatchProgress{}
	var got workflowWatchResult
	for tick := ctx.RequestAt; !tick.After(now); tick = tick.Add(time.Minute) {
		got = evaluateWorkflowWatch(id, m, tick, ctx, prog, tick)
	}
	return got
}

func assertWatchOnceAndContinuous(t *testing.T, id string, m machine, ctx workflowWatchContext, now time.Time, want workflowWatchVerdict) {
	t.Helper()
	once := evaluateWorkflowWatch(id, m, now, ctx, nil, now)
	cont := evaluateWorkflowWatchContinuous(id, m, ctx, now)
	if once.Verdict != want {
		t.Fatalf("watch --once at %v: %+v want %v", now, once, want)
	}
	if cont.Verdict != want {
		t.Fatalf("continuous watch at %v: %+v want %v", now, cont, want)
	}
	if once.Verdict != cont.Verdict {
		t.Fatalf("once %v != continuous %v at %v", once.Verdict, cont.Verdict, now)
	}
}

func TestEvaluateWorkflowWatchDoneOS(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	statusAt := mustUTC(2026, 1, 2, 10, 2)
	ssm := mustUTC(2026, 1, 2, 10, 3)
	files := map[string]time.Time{
		"boot/disk1": req,
		"status":     statusAt,
	}
	m := watchMachine(t, statusBody(starts, "disk1", "img1", ""), files)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 1}
	now := ssm
	got := evaluateWorkflowWatch("i-1", m, ssm, ctx, &workflowWatchProgress{}, now)
	if got.Verdict != workflowWatchDone {
		t.Fatalf("verdict=%v", got.Verdict)
	}
}

func TestEvaluateWorkflowWatchDoneMemoryOS(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	statusAt := mustUTC(2026, 1, 2, 10, 2)
	ssm := mustUTC(2026, 1, 2, 10, 3)
	files := map[string]time.Time{"boot/disk0": req, "status": statusAt}
	m := watchMachine(t, statusBody(stays, "disk0", "img1", ""), files)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0}
	got := evaluateWorkflowWatch("i-1", m, ssm, ctx, &workflowWatchProgress{}, ssm)
	if got.Verdict != workflowWatchDone {
		t.Fatalf("verdict=%v", got.Verdict)
	}
}

func TestEvaluateWorkflowWatchRepairDespiteInstall(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	statusAt := mustUTC(2026, 1, 2, 10, 2)
	ssm := mustUTC(2026, 1, 2, 10, 3)
	files := map[string]time.Time{
		"hold":           req,
		"disk1/install":  req,
		"disk1/nextboot": req,
		"status":         statusAt,
	}
	m := watchMachine(t, statusBody(stays, "disk0", "img1", ""), files)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0, Repair: true}
	got := evaluateWorkflowWatch("i-1", m, ssm, ctx, &workflowWatchProgress{}, ssm)
	if got.Verdict != workflowWatchDone {
		t.Fatalf("repair should finish with pending install markers: %+v", got)
	}
}

func TestEvaluateWorkflowWatchStaleStatus(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	statusAt := mustUTC(2026, 1, 2, 9, 59)
	ssm := mustUTC(2026, 1, 2, 10, 5)
	files := map[string]time.Time{"boot/disk1": req, "status": statusAt}
	m := watchMachine(t, statusBody(starts, "disk1", "img1", ""), files)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 1}
	got := evaluateWorkflowWatch("i-1", m, ssm, ctx, &workflowWatchProgress{}, ssm)
	if got.Verdict != workflowWatchPending {
		t.Fatalf("equal/old status must stay pending: %+v", got)
	}
}

func TestEvaluateWorkflowWatchStaysGoalOSFails(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	statusAt := mustUTC(2026, 1, 2, 10, 2)
	ssm := mustUTC(2026, 1, 2, 10, 3)
	files := map[string]time.Time{"boot/disk1": req, "status": statusAt}
	m := watchMachine(t, statusBody(stays, "disk0", "img1", ""), files)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 1}
	got := evaluateWorkflowWatch("i-1", m, ssm, ctx, &workflowWatchProgress{}, ssm)
	if got.Verdict != workflowWatchFailed || got.NextCmd == "" {
		t.Fatalf("stays with OS goal must fail: %+v", got)
	}
}

func TestEvaluateWorkflowWatchFailedInstallNotMemoryDone(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	statusAt := mustUTC(2026, 1, 2, 10, 2)
	ssm := mustUTC(2026, 1, 2, 10, 3)
	files := map[string]time.Time{
		"boot/disk0":    req,
		"disk1/install": req,
		"status":        statusAt,
	}
	m := watchMachine(t, statusBody(stays, "disk0", "", ""), files)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0}
	got := evaluateWorkflowWatch("i-1", m, ssm, ctx, &workflowWatchProgress{}, ssm)
	if got.Verdict != workflowWatchFailed {
		t.Fatalf("stays with install markers must not be done: %+v", got)
	}
}

func TestEvaluateWorkflowWatchSSMNotAfterStatus(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	statusAt := mustUTC(2026, 1, 2, 10, 2)
	ssm := statusAt
	files := map[string]time.Time{"boot/disk1": req, "status": statusAt}
	m := watchMachine(t, statusBody(starts, "disk1", "img1", ""), files)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 1}
	got := evaluateWorkflowWatch("i-1", m, ssm, ctx, &workflowWatchProgress{}, mustUTC(2026, 1, 2, 10, 5))
	if got.Verdict != workflowWatchPending {
		t.Fatalf("SSM equal to status must wait: %+v", got)
	}
}

func TestEvaluateWorkflowWatchTenMinuteNoProgress(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	start := mustUTC(2026, 1, 2, 10, 1)
	files := map[string]time.Time{"boot/disk0": req, "disk1/install": req}
	m := watchMachine(t, statusBody(runs, "disk0", "", ""), files)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0}
	prog := &workflowWatchProgress{}
	evaluateWorkflowWatch("i-1", m, start, ctx, prog, start)
	after := start.Add(workflowWatchHearTimeout + time.Second)
	got := evaluateWorkflowWatch("i-1", m, start, ctx, prog, after)
	if got.Verdict != workflowWatchFailed || got.Reason == "" {
		t.Fatalf("expected 10 minute failure: %+v", got)
	}
}

func TestEvaluateWorkflowWatchFifteenMinuteInstall(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	start := mustUTC(2026, 1, 2, 10, 1)
	files := map[string]time.Time{"boot/disk0": req, "disk1/install": req}
	files["status"] = start
	m := watchMachine(t, statusBody(runs, "disk0", "", ""), files)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0}
	prog := &workflowWatchProgress{}
	ssm := start
	evaluateWorkflowWatch("i-1", m, ssm, ctx, prog, start)
	for tick := time.Minute * 2; tick < lateInstall; tick += time.Minute * 2 {
		now := start.Add(tick)
		ssm = now
		evaluateWorkflowWatch("i-1", m, ssm, ctx, prog, now)
	}
	after := start.Add(lateInstall + time.Second)
	ssm = after
	got := evaluateWorkflowWatch("i-1", m, ssm, ctx, prog, after)
	if got.Verdict != workflowWatchFailed || !strings.Contains(got.Reason, "disk 1") {
		t.Fatalf("expected 15 minute install failure: %+v", got)
	}
}

func TestEvaluateWorkflowWatchDiskTwoTimerAfterDiskOne(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	t0 := mustUTC(2026, 1, 2, 10, 1)
	files := map[string]time.Time{
		"boot/disk0":    req,
		"disk1/install": req,
		"disk2/install": req,
	}
	files["status"] = t0
	m := watchMachine(t, statusBody(runs, "disk0", "", ""), files)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0}
	prog := &workflowWatchProgress{}
	evaluateWorkflowWatch("i-1", m, t0, ctx, prog, t0)
	if disk := workflowWatchInstallDisk(m, ctx); disk != 1 {
		t.Fatalf("only disk 1 install should be active, got %d", disk)
	}
	t1 := t0.Add(2 * time.Minute)
	files2 := maps.Clone(files)
	delete(files2, "disk1/install")
	files2["status"] = t1
	m2 := watchMachine(t, statusBody(runs, "disk0", "", ""), files2)
	if origin := workflowWatchInstallOrigin(m2, ctx, 2); !origin.Equal(t1) {
		t.Fatalf("disk 2 origin should be the completion runs at %v, got %v", t1, origin)
	}
	evaluateWorkflowWatch("i-1", m2, t1, ctx, prog, t1)
	for _, offset := range []time.Duration{4 * time.Minute, 8 * time.Minute} {
		step := t1.Add(offset)
		evaluateWorkflowWatch("i-1", m2, step, ctx, prog, step)
	}
	after := t1.Add(lateInstall - time.Minute)
	got := evaluateWorkflowWatch("i-1", m2, after, ctx, prog, after)
	if got.Verdict == workflowWatchFailed {
		t.Fatalf("disk2 install should not fail before 15 minutes from %v: %+v", t1, got)
	}
	after = t1.Add(lateInstall + time.Second)
	got = evaluateWorkflowWatch("i-1", m2, after, ctx, prog, after)
	if got.Verdict != workflowWatchFailed || !strings.Contains(got.Reason, "disk 2") {
		t.Fatalf("disk2 should fail after its own 15 minutes: %+v", got)
	}
}

func TestEvaluateWorkflowWatchIdenticalPollNoReset(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	t0 := mustUTC(2026, 1, 2, 10, 1)
	files := map[string]time.Time{"boot/disk0": req, "disk1/install": req}
	m := watchMachine(t, statusBody(runs, "disk0", "", ""), files)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0}
	prog := &workflowWatchProgress{}
	evaluateWorkflowWatch("i-1", m, t0, ctx, prog, t0)
	first := prog.lastHeard
	tMid := t0.Add(9 * time.Minute)
	evaluateWorkflowWatch("i-1", m, t0, ctx, prog, tMid)
	if !prog.lastHeard.Equal(first) {
		t.Fatalf("identical poll reset no-progress clock: was %v now %v", first, prog.lastHeard)
	}
	tLate := t0.Add(workflowWatchHearTimeout + time.Second)
	got := evaluateWorkflowWatch("i-1", m, t0, ctx, prog, tLate)
	if got.Verdict != workflowWatchFailed {
		t.Fatalf("expected failure after 10 minutes from first observation: %+v", got)
	}
}

func TestInferWorkflowWatchHoldWins(t *testing.T) {
	t.Parallel()
	hold := mustUTC(2026, 1, 2, 12, 0)
	boot := mustUTC(2026, 1, 2, 11, 0)
	files := map[string]time.Time{
		"hold":          hold,
		"boot/disk1":    boot,
		"disk1/install": boot,
	}
	ctx, ok := inferWorkflowWatch(files)
	if !ok || !ctx.RequestAt.Equal(hold) || ctx.GoalDisk != 0 || !ctx.Repair {
		t.Fatalf("hold wins: %+v ok=%v", ctx, ok)
	}
}

func TestInferWorkflowWatchBootAndGoal(t *testing.T) {
	t.Parallel()
	when := mustUTC(2026, 1, 2, 12, 0)
	files := map[string]time.Time{
		"boot/disk0":     when,
		"disk1/install":  when,
		"disk1/nextboot": when,
	}
	ctx, ok := inferWorkflowWatch(files)
	if !ok || !ctx.RequestAt.Equal(when) || ctx.GoalDisk != 1 || ctx.Repair {
		t.Fatalf("install+nextboot disk1: %+v ok=%v", ctx, ok)
	}
}

func TestInferWorkflowWatchBootAbsentMemoryOS(t *testing.T) {
	t.Parallel()
	when := mustUTC(2026, 1, 2, 12, 0)
	files := map[string]time.Time{"disk1/install": when}
	ctx, ok := inferWorkflowWatch(files)
	if !ok || !ctx.RequestAt.Equal(when) || ctx.GoalDisk != 0 {
		t.Fatalf("boot absent: %+v ok=%v", ctx, ok)
	}
}

func TestWatchOnceDisk1OverdueAfterRestart(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	now := req.Add(20 * time.Minute)
	fresh := now.Add(-time.Minute)
	files := map[string]time.Time{
		"boot/disk0":    req,
		"disk1/install": req,
		"status":        fresh,
	}
	m := watchMachine(t, statusBody(runs, "disk0", "", ""), files)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0}
	got := evaluateWorkflowWatch("i-1", m, now, ctx, nil, now)
	if got.Verdict != workflowWatchFailed || !strings.Contains(got.Reason, "disk 1") {
		t.Fatalf("fresh runs must not reset the disk 1 install deadline after restart: %+v", got)
	}
}

func TestWatchInstallDeadlineDisk1OnceAndContinuous(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	runsAt := req.Add(4 * time.Minute)
	files := map[string]time.Time{
		"boot/disk0":    req,
		"disk1/install": req,
		"status":        runsAt,
	}
	m := watchMachine(t, statusBody(runs, "disk0", "", ""), files)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0}
	min4 := runsAt
	assertWatchOnceAndContinuous(t, "i-1", m, ctx, min4, workflowWatchPending)
	min16 := req.Add(16 * time.Minute)
	assertWatchOnceAndContinuous(t, "i-1", m, ctx, min16, workflowWatchFailed)
}

func TestWatchInstallDeadlineDisk2OnceAndContinuous(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	runsAt := req.Add(4 * time.Minute)
	files := map[string]time.Time{
		"boot/disk0":    req,
		"disk2/install": req,
		"status":        runsAt,
	}
	m := watchMachine(t, statusBody(runs, "disk0", "", ""), files)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0}
	min4 := runsAt
	assertWatchOnceAndContinuous(t, "i-1", m, ctx, min4, workflowWatchPending)
	min16 := req.Add(16 * time.Minute)
	assertWatchOnceAndContinuous(t, "i-1", m, ctx, min16, workflowWatchPending)
	min20 := req.Add(20 * time.Minute)
	assertWatchOnceAndContinuous(t, "i-1", m, ctx, min20, workflowWatchFailed)
}

func TestWatchOnceAfterRestart(t *testing.T) {
	req := mustUTC(2026, 1, 2, 12, 0)
	now := req.Add(30 * time.Minute)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 2}
	files := map[string]time.Time{bootDisk2: req, "status": req}
	m := watchMachine(t, statusBody(starts, "disk2", "", "image"), files)
	if got := evaluateWorkflowWatch("i-1", m, now, ctx, nil, now); got.Verdict != workflowWatchFailed {
		t.Fatalf("an old OS ping must not hide a missing reboot: %+v", got)
	}
	files["status"] = req.Add(time.Minute)
	if got := evaluateWorkflowWatch("i-1", m, now, ctx, nil, now); got.Verdict != workflowWatchDone {
		t.Fatalf("a completed workflow must not time out on a later check: %+v", got)
	}
	delete(files, bootDisk2)
	files[bootDisk0] = req
	files["disk2/install"] = req
	m = watchMachine(t, statusBody(runs, "disk0", "", ""), files)
	if got := evaluateWorkflowWatch("i-1", m, now, ctx, nil, now); got.Verdict != workflowWatchFailed || !strings.Contains(got.Reason, "disk 2") {
		t.Fatalf("watch --once lost the install deadline: %+v", got)
	}
	files["status"] = now.Add(-2 * time.Minute)
	if got := evaluateWorkflowWatch("i-1", m, now, ctx, nil, now); got.Verdict != workflowWatchPending {
		t.Fatalf("a fresh disk 2 install must get its own deadline: %+v", got)
	}
}

func TestInferWorkflowWatchAmbiguous(t *testing.T) {
	now := mustUTC(2026, 1, 2, 12, 0)
	if _, ok := inferWorkflowWatch(map[string]time.Time{bootDisk1: now, bootDisk2: now}); ok {
		t.Fatal("watch guessed a goal from two conflicting boot markers")
	}
}
