//go:build !stage1

package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"
)

// workflowPollInterval is how long pollWorkflowWatch waits between S3 looks (section 11).
const workflowPollInterval = 5 * time.Second

// workflowPollWait blocks until the next poll or ctx ends. Tests replace it to avoid waiting.
var workflowPollWait = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Keep the initial goal even while the memory OS removes nextboot, install
// and boot/disk0 one at a time before writing the new boot marker.
type workflowWatchSeen struct {
	request       workflowWatchContext
	memoryOSRuns  bool
	images        [2]string
	install       [2]bool
	requestedBoot string
	ready         bool
}

func s3WholeSecond(t time.Time) time.Time {
	return t.UTC().Truncate(time.Second)
}

func entryForKey(entries []entry, key string) (entry, bool) {
	for _, e := range entries {
		if e.key == key {
			return e, true
		}
	}
	return entry{}, false
}

// workflowWatchMachine reads instances/<id>/ from a listing. It loads status when present and does not
// use EC2, definitions, or reports. Broken settings under hold are ignored. deferPending is true when
// S3 is still changing between list and read and this poll must not decide yet.
func workflowWatchMachine(ctx context.Context, a *account, id string, files map[string]time.Time) (machine, bool, error) {
	m := machine{id: id, files: files}
	if !filePresent(files, "status") {
		return m, false, nil
	}
	obj, err := a.read(ctx, instanceFile(id, "status"))
	if err != nil {
		return machine{}, false, err
	}
	// A new status may have replaced the listed one before GetObject.
	// Its contents and the time we compare with SSM must go together.
	if !obj.found {
		delete(files, "status")
		return m, false, nil
	}
	m.status = parseStatus(obj.data)
	entries, err := a.list(ctx, instanceFile(id, ""))
	if err != nil {
		return machine{}, false, err
	}
	m.files = folders(entries)[id]
	relisted, ok := entryForKey(entries, instanceFile(id, "status"))
	if !ok || s3WholeSecond(relisted.modified) != s3WholeSecond(obj.modified) || relisted.etag != obj.etag {
		return m, true, nil
	}
	return m, false, nil
}

func (c *call) printWorkflowWatchChanges(m machine, watchCtx workflowWatchContext, seen *workflowWatchSeen) {
	fresh := m.files["status"].After(watchCtx.RequestAt)
	working := fresh && m.status.word == runs
	if working && !seen.memoryOSRuns {
		c.say("%s: the memory OS runs", m.label())
	}
	seen.memoryOSRuns = working
	for i := range seen.images {
		disk := i + 1
		img := installedDiskImage(m, disk)
		if fresh && img != diskImageUnknown {
			if img != "" && img != seen.images[i] {
				c.say("%s: OS disk %d is installed (%s)", m.label(), disk, img)
			}
			seen.images[i] = img
		}
		here := filePresent(m.files, fmt.Sprintf("disk%d/install", disk))
		if seen.install[i] && !here {
			c.say("%s: disk %d install is gone", m.label(), disk)
		}
		seen.install[i] = here
	}
	boot := requestedBoot(m)
	if seen.ready && boot != seen.requestedBoot {
		c.say("%s: boot/ says %s", m.label(), boot)
	}
	seen.requestedBoot = boot
	seen.ready = true
}

var workflowWatchRequestMarkerKeys = []string{bootDisk0, bootDisk1, bootDisk2, "disk1/install", "disk2/install", "disk1/nextboot", "disk2/nextboot"}

func workflowWatchRequestMarkersAbsent(files map[string]time.Time) bool {
	for _, k := range workflowWatchRequestMarkerKeys {
		if filePresent(files, k) {
			return false
		}
	}
	return true
}

// workflowWatchHandoverFailedBare is after install cleanup removed every request marker but boot/diskN never appeared (section 7).
func workflowWatchHandoverFailedBare(m machine, files map[string]time.Time) bool {
	return workflowWatchRequestMarkersAbsent(files) && m.status.word == stays && statusReportsHandoverFailed(m.status)
}

func workflowWatchHandoverGap(files map[string]time.Time, m machine, now time.Time) bool {
	if !workflowWatchRequestMarkersAbsent(files) {
		return false
	}
	statusAt := files["status"]
	return m.status.word == runs && !statusAt.IsZero() && now.Sub(statusAt) < workflowWatchHearTimeout
}

func workflowWatchInferFail(id string) error {
	return fmt.Errorf("%s: could not infer a single workflow request from S3, run ec2-install-boot instance show %s", id, id)
}

func workflowWatchResolveContext(id string, files map[string]time.Time, fixed *workflowWatchContext, seen *workflowWatchSeen, m machine, now time.Time) (workflowWatchContext, error) {
	if fixed != nil {
		return *fixed, nil
	}
	ctx := seen.request
	if ctx.GoalDisk > 0 || ctx.Repair {
		if inferred, ok := inferWorkflowWatch(files); ok && inferred.GoalDisk > 0 && inferred.RequestAt.After(ctx.RequestAt) {
			ctx.RequestAt = inferred.RequestAt
		}
	} else if inferred, ok := inferWorkflowWatch(files); ok {
		ctx = inferred
	} else if _, errs, _ := classifyRequest(slices.Collect(maps.Keys(files))); len(errs) > 0 {
		return workflowWatchContext{}, workflowWatchInferFail(id)
	} else if workflowWatchHandoverFailedBare(m, files) {
		ctx = workflowWatchContext{}
	} else if workflowWatchRequestMarkersAbsent(files) && m.status.word == runs && filePresent(files, "status") {
		// Memory OS is finishing boot/ handover; infer has no marker time (sections 7, 11).
		ctx = workflowWatchContext{}
	} else if !workflowWatchHandoverGap(files, m, now) {
		return workflowWatchContext{}, workflowWatchInferFail(id)
	}
	seen.request = ctx
	return ctx, nil
}

func (c *call) sayWorkflowWatchFinish(r workflowWatchResult, m machine) {
	switch r.Verdict {
	case workflowWatchDone:
		c.say("%s: done", m.label())
	case workflowWatchFailed:
		c.say("%s: failed: %s", m.label(), r.Reason)
		for _, line := range r.Log {
			c.say("%s", line)
		}
		if r.NextCmd != "" {
			c.say("%s: next: %s", m.label(), r.NextCmd)
		}
	}
}

// workflowWatchRound lists S3, optionally infers the request, evaluates once, and prints new events.
func (c *call) workflowWatchRound(ctx context.Context, id string, fixed *workflowWatchContext, prog *workflowWatchProgress, seen *workflowWatchSeen, now time.Time) (workflowWatchResult, error) {
	fresh := c.fresh()
	// Status must be read after SSM. Stage 1 can fail after writing starts and the memory OS can write stays while SSM answers.
	pings, err := fresh.pings(ctx, id)
	if err != nil {
		return workflowWatchResult{}, err
	}
	ssm := pings[id].last
	entries, err := fresh.list(ctx, instanceFile(id, ""))
	if err != nil {
		return workflowWatchResult{}, err
	}
	files := folders(entries)[id]
	m, deferPending, err := workflowWatchMachine(ctx, fresh, id, files)
	if err != nil {
		return workflowWatchResult{}, err
	}
	if deferPending {
		return workflowWatchResult{Verdict: workflowWatchPending}, nil
	}
	watchCtx, err := workflowWatchResolveContext(id, m.files, fixed, seen, m, now)
	if err != nil {
		return workflowWatchResult{}, err
	}
	if watchCtx.RequestAt.IsZero() && fixed == nil &&
		!(workflowWatchRequestMarkersAbsent(m.files) && filePresent(m.files, "status")) {
		return workflowWatchResult{Verdict: workflowWatchPending}, nil
	}
	c.printWorkflowWatchChanges(m, watchCtx, seen)
	r := evaluateWorkflowWatch(id, m, ssm, watchCtx, prog, now)
	if r.Verdict == workflowWatchDone || r.Verdict == workflowWatchFailed {
		c.sayWorkflowWatchFinish(r, m)
	}
	return r, nil
}

// pollWorkflowWatch follows one instance. With no fixed goal, the first
// listing supplies the request. Only the caller decides the process exit code.
func (c *call) pollWorkflowWatch(ctx context.Context, id string, fixed *workflowWatchContext, once bool) (workflowWatchResult, error) {
	var prog workflowWatchProgress
	var seen workflowWatchSeen
	for {
		r, err := c.workflowWatchRound(ctx, id, fixed, &prog, &seen, time.Now())
		if err != nil || r.Verdict != workflowWatchPending || once {
			return r, err
		}
		if err := workflowPollWait(ctx, workflowPollInterval); err != nil {
			return r, err
		}
	}
}
