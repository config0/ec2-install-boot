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

func TestEvaluateWorkflowWatchHandoverFailedStaysNotDone(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	statusAt := mustUTC(2026, 1, 2, 10, 2)
	ssm := mustUTC(2026, 1, 2, 10, 3)
	files := map[string]time.Time{"boot/disk0": req, "status": statusAt}
	body := statusBodyAt(statusAt, stays, "disk0", "img1", "") + statusLineHandoverFailed + "\n"
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0}
	for i, prog := range []*workflowWatchProgress{nil, {}} {
		m := watchMachine(t, body, files)
		got := evaluateWorkflowWatch("i-1", m, ssm, ctx, prog, ssm)
		if got.Verdict != workflowWatchFailed || got.Reason == "" {
			t.Fatalf("case %d: handover failed stays must not finish as memory goal: %+v", i, got)
		}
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

func TestWatchInstallDeadlineOnceAndContinuous(t *testing.T) {
	cases := []struct {
		name string
		disk int
		dual bool
	}{
		{"disk1", 1, false},
		{"disk2", 2, false},
		{"dual", 2, true},
	}
	req := mustUTC(2026, 1, 2, 10, 0)
	runsAt := req.Add(4 * time.Minute)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 0}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			phase, origin, start := runsAt, req, runsAt
			if tc.disk == 2 {
				origin = runsAt
			}
			if tc.dual {
				phase = req.Add(10 * time.Minute)
				origin = phase
				start = runsAt
			}
			end, retryAt := origin.Add(16*time.Minute), origin.Add(14*time.Minute)
			wantReason := "disk 1"
			if tc.disk == 2 {
				wantReason = "disk 2"
			}
			prog := &workflowWatchProgress{}
			for tick := start; !tick.After(end); tick = tick.Add(time.Minute) {
				files := map[string]time.Time{"boot/disk0": req}
				bodyPhase := runsAt
				if tc.dual && tick.Before(phase) {
					files["disk1/install"], files["disk2/install"] = req, req
				} else if tc.dual {
					files["disk2/install"] = req
					bodyPhase = phase
				} else if tc.disk == 1 {
					files["disk1/install"] = req
				} else {
					files["disk2/install"] = req
				}
				if tick.Before(retryAt) {
					files["status"] = bodyPhase
				} else {
					files["status"] = tick
				}
				body := statusBodyAt(bodyPhase, runs, "disk0", "", "")
				m := watchMachine(t, body, files)
				want := workflowWatchPending
				if tick.Equal(end) {
					want = workflowWatchFailed
				}
				for _, got := range []workflowWatchResult{
					evaluateWorkflowWatch("i-1", m, tick, ctx, prog, tick),
					evaluateWorkflowWatch("i-1", m, tick, ctx, nil, tick),
				} {
					switch want {
					case workflowWatchPending:
						if got.Verdict != workflowWatchPending {
							t.Fatalf("%s %v: %+v want pending", tc.name, tick, got)
						}
					case workflowWatchFailed:
						if got.Verdict != workflowWatchFailed || !strings.Contains(got.Reason, wantReason) {
							t.Fatalf("%s %v: %+v want failed %s", tc.name, tick, got, wantReason)
						}
					}
				}
			}
		})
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

func TestEvaluateWorkflowWatchIdleOldOSPingWithInstallMarker(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	oldStarts := mustUTC(2026, 1, 2, 9, 55)
	ssm := mustUTC(2026, 1, 2, 10, 5)
	files := map[string]time.Time{
		"boot/disk2":    req,
		"disk2/install": req,
		"status":        oldStarts,
	}
	m := watchMachine(t, statusBodyAt(oldStarts, starts, "disk1", "img1", ""), files)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 2}
	prog := &workflowWatchProgress{}
	evaluateWorkflowWatch("i-1", m, ssm, ctx, prog, ssm)
	after := req.Add(workflowWatchHearTimeout + time.Second)
	got := evaluateWorkflowWatch("i-1", m, after, ctx, prog, after)
	if got.Verdict != workflowWatchFailed || got.Reason == "" {
		t.Fatalf("install marker and stale starts must not let old OS SSM postpone 10 minutes: %+v", got)
	}
}

func TestEvaluateWorkflowWatchGoalDisk2HandoffNoStarts(t *testing.T) {
	t.Parallel()
	req := mustUTC(2026, 1, 2, 10, 0)
	runsAt := mustUTC(2026, 1, 2, 10, 8)
	boot2 := mustUTC(2026, 1, 2, 10, 9)
	ctx := workflowWatchContext{RequestAt: req, GoalDisk: 2}
	evalAt := func(prog *workflowWatchProgress, at time.Time) workflowWatchResult {
		files := map[string]time.Time{bootDisk2: boot2, "status": runsAt}
		m := watchMachine(t, statusBodyAt(runsAt, runs, "disk0", "img1", "img2"), files)
		ssm := at.Add(-time.Minute)
		if ssm.Before(boot2) {
			ssm = boot2.Add(30 * time.Second)
		}
		return evaluateWorkflowWatch("i-1", m, ssm, ctx, prog, at)
	}
	prog := &workflowWatchProgress{}
	evalAt(prog, boot2.Add(2*time.Minute))
	for ping := boot2.Add(3 * time.Minute); ping.Before(boot2.Add(workflowWatchHearTimeout)); ping = ping.Add(2 * time.Minute) {
		if got := evalAt(prog, ping); got.Verdict != workflowWatchPending {
			t.Fatalf("idle SSM at %v should stay pending: %+v", ping, got)
		}
	}
	after := boot2.Add(workflowWatchHearTimeout + time.Second)
	for i, prog := range []*workflowWatchProgress{prog, nil} {
		got := evalAt(prog, after)
		if got.Verdict != workflowWatchFailed || got.Reason == "" {
			t.Fatalf("case %d: want 10 minute failure after boot/disk2: %+v", i, got)
		}
	}
}
