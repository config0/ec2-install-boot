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

func statusBodyAt(at time.Time, word, boot, disk1, disk2 string) string {
	return at.UTC().Format(time.RFC3339) + " abc " + word + "\nBOOT=" + boot + "\nDISK1=" + disk1 + "\nDISK2=" + disk2 + "\n"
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

// watchStep is one poll in a continuous workflow watch test.
type watchStep struct {
	when time.Time
	m    machine
	ssm  time.Time
}

func runWatchContinuous(id string, ctx workflowWatchContext, steps []watchStep) workflowWatchResult {
	prog := &workflowWatchProgress{}
	var got workflowWatchResult
	for _, step := range steps {
		got = evaluateWorkflowWatch(id, step.m, step.ssm, ctx, prog, step.when)
		if got.Verdict != workflowWatchPending {
			return got
		}
	}
	return got
}

func watchStepsEveryMinute(from, through time.Time, m machine) []watchStep {
	var steps []watchStep
	for tick := from; !tick.After(through); tick = tick.Add(time.Minute) {
		steps = append(steps, watchStep{when: tick, m: m, ssm: tick})
	}
	return steps
}

func assertWatchOnceAndContinuous(t *testing.T, id string, steps []watchStep, ctx workflowWatchContext, want workflowWatchVerdict) {
	t.Helper()
	if len(steps) == 0 {
		t.Fatal("no watch steps")
	}
	end := steps[len(steps)-1]
	once := evaluateWorkflowWatch(id, end.m, end.ssm, ctx, nil, end.when)
	cont := runWatchContinuous(id, ctx, steps)
	if once.Verdict != want {
		t.Fatalf("watch --once at %v: %+v want %v", end.when, once, want)
	}
	if cont.Verdict != want {
		t.Fatalf("continuous watch at %v: %+v want %v", end.when, cont, want)
	}
	if once.Verdict != cont.Verdict {
		t.Fatalf("once %v != continuous %v at %v", once.Verdict, cont.Verdict, end.when)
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
	m := watchMachine(t, statusBodyAt(statusAt, starts, "disk1", "img1", ""), files)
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
	m := watchMachine(t, statusBodyAt(statusAt, stays, "disk0", "img1", ""), files)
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
	m := watchMachine(t, statusBodyAt(statusAt, stays, "disk0", "img1", ""), files)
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
	m := watchMachine(t, statusBodyAt(statusAt, starts, "disk1", "img1", ""), files)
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
	m := watchMachine(t, statusBodyAt(statusAt, stays, "disk0", "img1", ""), files)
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
	m := watchMachine(t, statusBodyAt(statusAt, stays, "disk0", "", ""), files)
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
	m := watchMachine(t, statusBodyAt(statusAt, starts, "disk1", "img1", ""), files)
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
	m := watchMachine(t, statusBodyAt(start, runs, "disk0", "", ""), files)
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
	m := watchMachine(t, statusBodyAt(start, runs, "disk0", "", ""), files)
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
	m := watchMachine(t, statusBodyAt(t0, runs, "disk0", "", ""), files)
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
	m2 := watchMachine(t, statusBodyAt(t1, runs, "disk0", "", ""), files2)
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
	m := watchMachine(t, statusBodyAt(t0, runs, "disk0", "", ""), files)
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
	m := watchMachine(t, statusBodyAt(fresh, runs, "disk0", "", ""), files)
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
	mEarly := watchMachine(t, statusBodyAt(runsAt, runs, "disk0", "", ""), files)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0}
	assertWatchOnceAndContinuous(t, "i-1", watchStepsEveryMinute(req, runsAt, mEarly), ctx, workflowWatchPending)
	mLate := mEarly
	assertWatchOnceAndContinuous(t, "i-1", watchStepsEveryMinute(req, req.Add(16*time.Minute), mLate), ctx, workflowWatchFailed)
}

func TestWatchInstallDeadlineDisk2OnceAndContinuous(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	runsAt := req.Add(4 * time.Minute)
	base := map[string]time.Time{
		"boot/disk0":    req,
		"disk2/install": req,
		"status":        runsAt,
	}
	m := watchMachine(t, statusBodyAt(runsAt, runs, "disk0", "", ""), base)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0}
	assertWatchOnceAndContinuous(t, "i-1", watchStepsEveryMinute(runsAt, runsAt, m), ctx, workflowWatchPending)
	assertWatchOnceAndContinuous(t, "i-1", watchStepsEveryMinute(runsAt, req.Add(18*time.Minute), m), ctx, workflowWatchPending)
	assertWatchOnceAndContinuous(t, "i-1", watchStepsEveryMinute(runsAt, req.Add(20*time.Minute), m), ctx, workflowWatchFailed)
}

func TestWatchInstallDeadlineDisk2RetryS3PreservesBodyTime(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	phaseStart := req.Add(4 * time.Minute)
	retryAt := req.Add(14 * time.Minute)
	endPending := phaseStart.Add(lateInstall - time.Minute)
	endFail := phaseStart.Add(lateInstall + time.Minute)
	body := statusBodyAt(phaseStart, runs, "disk0", "", "") + "retry log\n"

	baseFiles := map[string]time.Time{
		"boot/disk0":    req,
		"disk2/install": req,
	}
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0}

	var steps []watchStep
	for tick := phaseStart; tick.Before(retryAt); tick = tick.Add(time.Minute) {
		f := maps.Clone(baseFiles)
		f["status"] = phaseStart
		steps = append(steps, watchStep{
			when: tick,
			m:    watchMachine(t, body, f),
			ssm:  tick,
		})
	}
	for tick := retryAt; !tick.After(endFail); tick = tick.Add(time.Minute) {
		f := maps.Clone(baseFiles)
		f["status"] = tick
		steps = append(steps, watchStep{
			when: tick,
			m:    watchMachine(t, body, f),
			ssm:  tick,
		})
	}

	pendingSteps := steps[:0]
	for _, s := range steps {
		if !s.when.After(endPending) {
			pendingSteps = append(pendingSteps, s)
		}
	}
	assertWatchOnceAndContinuous(t, "i-1", pendingSteps, ctx, workflowWatchPending)
	assertWatchOnceAndContinuous(t, "i-1", steps, ctx, workflowWatchFailed)
}

func TestWatchInstallDeadlineDualDiskRetryPreservesDisk2Phase(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	disk1Runs := req.Add(time.Minute)
	disk2Phase := req.Add(10 * time.Minute)
	retryAt := req.Add(14 * time.Minute)
	endPending := disk2Phase.Add(lateInstall - time.Minute)
	endFail := disk2Phase.Add(lateInstall + time.Minute)

	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0}
	var steps []watchStep

	disk1Files := map[string]time.Time{
		"boot/disk0":    req,
		"disk1/install": req,
		"disk2/install": req,
		"status":        disk1Runs,
	}
	disk1Body := statusBodyAt(disk1Runs, runs, "disk0", "", "")
	for tick := disk1Runs; tick.Before(disk2Phase); tick = tick.Add(time.Minute) {
		steps = append(steps, watchStep{when: tick, m: watchMachine(t, disk1Body, disk1Files), ssm: tick})
	}

	disk2Files := map[string]time.Time{
		"boot/disk0":    req,
		"disk2/install": req,
	}
	disk2Body := statusBodyAt(disk2Phase, runs, "disk0", "", "") + "installing disk2\n"
	for tick := disk2Phase; tick.Before(retryAt); tick = tick.Add(time.Minute) {
		f := maps.Clone(disk2Files)
		f["status"] = disk2Phase
		steps = append(steps, watchStep{when: tick, m: watchMachine(t, disk2Body, f), ssm: tick})
	}
	for tick := retryAt; !tick.After(endFail); tick = tick.Add(time.Minute) {
		f := maps.Clone(disk2Files)
		f["status"] = tick
		steps = append(steps, watchStep{when: tick, m: watchMachine(t, disk2Body, f), ssm: tick})
	}

	var pending []watchStep
	for _, s := range steps {
		if !s.when.After(endPending) {
			pending = append(pending, s)
		}
	}
	assertWatchOnceAndContinuous(t, "i-1", pending, ctx, workflowWatchPending)
	assertWatchOnceAndContinuous(t, "i-1", steps, ctx, workflowWatchFailed)
}

func TestWatchInstallDeadlineDisk1RetryS3PreservesRequestOrigin(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	runsAt := req.Add(4 * time.Minute)
	retryAt := req.Add(14 * time.Minute)
	endFail := req.Add(lateInstall + time.Minute)
	body := statusBodyAt(runsAt, runs, "disk0", "", "") + "retry\n"

	baseFiles := map[string]time.Time{
		"boot/disk0":    req,
		"disk1/install": req,
	}
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0}

	var steps []watchStep
	for tick := runsAt; !tick.After(endFail); tick = tick.Add(time.Minute) {
		f := maps.Clone(baseFiles)
		if tick.Before(retryAt) {
			f["status"] = runsAt
		} else {
			f["status"] = tick
		}
		steps = append(steps, watchStep{
			when: tick,
			m:    watchMachine(t, body, f),
			ssm:  tick,
		})
	}
	assertWatchOnceAndContinuous(t, "i-1", steps, ctx, workflowWatchFailed)
	if origin := workflowWatchInstallOrigin(watchMachine(t, body, baseFiles), ctx, 1); !origin.Equal(req) {
		t.Fatalf("disk 1 origin must stay request time: got %v", origin)
	}
}

func TestWatchOnceAfterRestart(t *testing.T) {
	req := mustUTC(2026, 1, 2, 12, 0)
	now := req.Add(30 * time.Minute)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 2}
	files := map[string]time.Time{bootDisk2: req, "status": req}
	m := watchMachine(t, statusBodyAt(req, starts, "disk2", "", "image"), files)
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
	m = watchMachine(t, statusBodyAt(req, runs, "disk0", "", ""), files)
	if got := evaluateWorkflowWatch("i-1", m, now, ctx, nil, now); got.Verdict != workflowWatchFailed || !strings.Contains(got.Reason, "disk 2") {
		t.Fatalf("watch --once lost the install deadline: %+v", got)
	}
	fresh := now.Add(-2 * time.Minute)
	files["status"] = fresh
	m = watchMachine(t, statusBodyAt(fresh, runs, "disk0", "", ""), files)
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
