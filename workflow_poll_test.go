//go:build !stage1

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

func pollCall(t *testing.T, w *world, fixed *workflowWatchContext, once bool) (workflowWatchResult, error, string) {
	t.Helper()
	ctx := context.Background()
	a, err := openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	c := &call{account: a, out: &buf}
	r, readErr := c.pollWorkflowWatch(ctx, "i-1", fixed, once)
	return r, readErr, buf.String()
}

func roundCall(t *testing.T, w *world, fixed *workflowWatchContext, prog *workflowWatchProgress, seen *workflowWatchSeen, now time.Time) (workflowWatchResult, error, string) {
	t.Helper()
	ctx := context.Background()
	a, err := openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	c := &call{account: a, out: &buf}
	r, readErr := c.workflowWatchRound(ctx, "i-1", fixed, prog, seen, now)
	return r, readErr, buf.String()
}

func TestPollWorkflowWatchDoneOnce(t *testing.T) {
	w := newWorld(t)
	reqAgo := 30 * time.Minute
	w.aged("instances/i-1/boot/disk1", "", reqAgo)
	w.aged("instances/i-1/status", statusBody(starts, "disk1", "img1", ""), 10*time.Minute)
	w.Instances["i-1"].Ping = time.Now()
	fixed := &workflowWatchContext{RequestAt: time.Now().Add(-reqAgo), GoalDisk: 1}
	w.Calls()
	r, readErr, out := pollCall(t, w, fixed, true)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if r.Verdict != workflowWatchDone {
		t.Fatalf("verdict %v", r.Verdict)
	}
	for _, want := range []string{"done", "Stage 1 reported starts for disk1", "later SSM ping (recent)", "Stage 2 and service health unverified"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
	for _, c := range w.Calls() {
		if strings.HasPrefix(c, "ec2:") || strings.HasPrefix(c, "s3:PutObject") || strings.HasPrefix(c, "s3:DeleteObject") {
			t.Fatalf("watch must not write: %s", c)
		}
	}
}

func TestWorkflowWatchDoneWithStalePing(t *testing.T) {
	w := newWorld(t)
	w.aged("instances/i-1/boot/disk2", "", 30*time.Minute)
	w.aged("instances/i-1/status", statusBody(starts, "disk2", "", "img2"), 20*time.Minute)
	w.Instances["i-1"].Ping = time.Now().Add(-15 * time.Minute)
	w.ok("workflow watch i-1 --once", "done", "Stage 1 reported starts for disk2", "later SSM ping (now stale)", "Stage 2 and service health unverified")
}

func TestPollWorkflowWatchFailedOnce(t *testing.T) {
	w := newWorld(t)
	reqAgo := 30 * time.Minute
	w.aged("instances/i-1/boot/disk1", "", reqAgo)
	w.aged("instances/i-1/status", statusBody(stays, "disk0", "img1", ""), 10*time.Minute)
	w.Instances["i-1"].Ping = time.Now()
	fixed := &workflowWatchContext{RequestAt: time.Now().Add(-reqAgo), GoalDisk: 1}
	r, readErr, out := pollCall(t, w, fixed, true)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if r.Verdict != workflowWatchFailed || r.NextCmd == "" {
		t.Fatalf("result %+v", r)
	}
	if !strings.Contains(out, "failed:") || !strings.Contains(out, "next:") {
		t.Fatalf("output: %q", out)
	}
}

func TestPollWorkflowWatchPendingOnce(t *testing.T) {
	w := newWorld(t)
	reqAgo := 2 * time.Minute
	w.aged("instances/i-1/boot/disk1", "", reqAgo)
	w.Instances["i-1"].Ping = time.Now()
	fixed := &workflowWatchContext{RequestAt: time.Now().Add(-reqAgo), GoalDisk: 1}
	r, readErr, _ := pollCall(t, w, fixed, true)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if r.Verdict != workflowWatchPending {
		t.Fatalf("verdict %v", r.Verdict)
	}
}

func TestPollWorkflowWatchDeniedList(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/boot/disk1", "")
	w.Fail = func(call string) (int, string) {
		if call == "s3:ListBucket" {
			return 403, "AccessDenied"
		}
		return 0, ""
	}
	req := time.Now()
	_, readErr, _ := pollCall(t, w, &workflowWatchContext{RequestAt: req, GoalDisk: 1}, true)
	if readErr == nil {
		t.Fatal("want list read error")
	}
}

func TestPollWorkflowWatchDeniedStatus(t *testing.T) {
	w := newWorld(t)
	req := time.Now()
	w.write("instances/i-1/boot/disk1", "")
	w.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
	w.Fail = func(call string) (int, string) {
		if call == "s3:GetObject instances/i-1/status" {
			return 403, "AccessDenied"
		}
		return 0, ""
	}
	_, readErr, _ := pollCall(t, w, &workflowWatchContext{RequestAt: req, GoalDisk: 1}, true)
	if readErr == nil {
		t.Fatal("want status read error")
	}
}

func TestPollWorkflowWatchDeniedSSM(t *testing.T) {
	w := newWorld(t)
	req := time.Now()
	w.write("instances/i-1/boot/disk1", "")
	w.Fail = func(call string) (int, string) {
		if call == "ssm:DescribeInstanceInformation" {
			return 403, "AccessDenied"
		}
		return 0, ""
	}
	_, readErr, _ := pollCall(t, w, &workflowWatchContext{RequestAt: req, GoalDisk: 1}, true)
	if readErr == nil {
		t.Fatal("want ssm read error")
	}
}

func TestPollWorkflowWatchInferFromS3(t *testing.T) {
	w := newWorld(t)
	reqAgo := 30 * time.Minute
	w.aged("instances/i-1/boot/disk1", "", reqAgo)
	w.aged("instances/i-1/status", statusBody(starts, "disk1", "img1", ""), 10*time.Minute)
	w.Instances["i-1"].Ping = time.Now()
	r, readErr, _ := pollCall(t, w, nil, true)
	if readErr != nil || r.Verdict != workflowWatchDone {
		t.Fatalf("read=%v verdict=%v", readErr, r.Verdict)
	}
}

func TestPollWorkflowWatchInferFails(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/boot/disk1", "")
	w.write("instances/i-1/boot/disk2", "")
	_, readErr, _ := pollCall(t, w, nil, true)
	if readErr == nil {
		t.Fatal("want infer read error")
	}
}

func TestPollWorkflowWatchHoldIgnoresBrokenSettings(t *testing.T) {
	w := newWorld(t)
	reqAgo := 30 * time.Minute
	w.aged("instances/i-1/hold", "", reqAgo)
	w.write("instances/i-1/boot/disk1", "")
	w.write("instances/i-1/boot/disk2", "")
	w.write("instances/i-1/disk1/definition.env", "STAGE1_IMAGE=\n")
	w.aged("instances/i-1/status", statusBody(stays, "disk0", "", ""), 10*time.Minute)
	w.Instances["i-1"].Ping = time.Now()
	fixed := &workflowWatchContext{RequestAt: time.Now().Add(-reqAgo), GoalDisk: 0, Repair: true}
	r, readErr, out := pollCall(t, w, fixed, true)
	if readErr != nil || r.Verdict != workflowWatchDone {
		t.Fatalf("read=%v verdict=%v", readErr, r.Verdict)
	}
	if !strings.Contains(out, "memory OS reported stays") || !strings.Contains(out, "later SSM ping (recent)") || strings.Contains(out, "Stage 2") {
		t.Fatalf("repair output: %q", out)
	}
}

func TestPollWorkflowWatchPrintsChanges(t *testing.T) {
	w := newWorld(t)
	reqAgo := 5 * time.Minute
	w.aged("instances/i-1/boot/disk0", "", reqAgo)
	w.aged("instances/i-1/disk1/install", "", reqAgo)
	w.aged("instances/i-1/status", statusBody(runs, "disk0", "", ""), 3*time.Minute)
	req := time.Now().Add(-reqAgo)
	fixed := &workflowWatchContext{RequestAt: req, GoalDisk: 0}
	seen := &workflowWatchSeen{}
	prog := &workflowWatchProgress{}
	now := time.Now()
	_, readErr, out := roundCall(t, w, fixed, prog, seen, now)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !strings.Contains(out, "the memory OS runs") {
		t.Fatalf("round1: %q", out)
	}
	w.aged("instances/i-1/status", statusBody(runs, "disk0", "img-new", ""), time.Minute)
	_, readErr, out = roundCall(t, w, fixed, prog, seen, now.Add(30*time.Second))
	if readErr != nil || !strings.Contains(out, "OS disk 1 is installed") {
		t.Fatalf("install image read=%v out=%q", readErr, out)
	}
	if err := os.Remove(filepath.Join(w.Dir, "instances/i-1/disk1/install")); err != nil {
		t.Fatal(err)
	}
	_, readErr, out = roundCall(t, w, fixed, prog, seen, now.Add(time.Minute))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !strings.Contains(out, "disk 1 install is gone") {
		t.Fatalf("round2: %q", out)
	}
	if err := os.Remove(filepath.Join(w.Dir, "instances/i-1/boot/disk0")); err != nil {
		t.Fatal(err)
	}
	w.write("instances/i-1/boot/disk1", "")
	_, readErr, out = roundCall(t, w, fixed, prog, seen, now.Add(2*time.Minute))
	if readErr != nil || !strings.Contains(out, "boot/ says disk1") {
		t.Fatalf("boot change read=%v out=%q", readErr, out)
	}
}

func TestPollWorkflowWatchStatusProgression(t *testing.T) {
	w := newWorld(t)
	reqAgo := 2 * time.Minute
	w.aged("instances/i-1/boot/disk1", "", reqAgo)
	w.Instances["i-1"].Ping = time.Now()
	fixed := &workflowWatchContext{RequestAt: time.Now().Add(-reqAgo), GoalDisk: 1}
	prog := &workflowWatchProgress{}
	seen := &workflowWatchSeen{}
	r, readErr, _ := roundCall(t, w, fixed, prog, seen, time.Now())
	if readErr != nil || r.Verdict != workflowWatchPending {
		t.Fatalf("first: read=%v %+v", readErr, r)
	}
	w.aged("instances/i-1/status", statusBody(starts, "disk1", "img1", ""), time.Minute)
	w.Instances["i-1"].Ping = time.Now()
	r, readErr, _ = roundCall(t, w, fixed, prog, seen, time.Now())
	if readErr != nil || r.Verdict != workflowWatchDone {
		t.Fatalf("second: read=%v %+v", readErr, r)
	}
}

func TestPollWorkflowWatchContextCancel(t *testing.T) {
	w := newWorld(t)
	req := time.Now()
	w.aged("instances/i-1/boot/disk1", "", time.Minute)
	w.Instances["i-1"].Ping = time.Now()
	a, err := openAccount(context.Background(), fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &call{account: a, out: io.Discard}
	fixed := &workflowWatchContext{RequestAt: req, GoalDisk: 1}
	defer cancel()
	old := workflowPollWait
	t.Cleanup(func() { workflowPollWait = old })
	workflowPollWait = func(ctx context.Context, d time.Duration) error {
		cancel()
		return old(ctx, d)
	}
	r, err := c.pollWorkflowWatch(ctx, "i-1", fixed, false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("watch did not return cancellation: %v", err)
	}
	if r.Verdict != workflowWatchPending {
		t.Fatalf("verdict %v", r.Verdict)
	}
}

func TestPollWorkflowMemoryOSSameSecondInstallClearedOnStatusGet(t *testing.T) {
	w := newWorld(t)
	reqAgo := 4 * time.Minute
	w.aged("instances/i-1/boot/disk0", "", reqAgo)
	w.aged("instances/i-1/disk1/install", "", reqAgo)
	statusAt := time.Now().UTC().Add(-reqAgo + time.Minute).Truncate(time.Second)
	w.write("instances/i-1/status", statusBody(runs, "disk0", "img1", ""))
	statusPath := filepath.Join(w.Dir, "instances/i-1/status")
	if err := os.Chtimes(statusPath, statusAt, statusAt); err != nil {
		t.Fatal(err)
	}
	w.Instances["i-1"].Ping = statusAt.Add(-30 * time.Second)
	fixed := &workflowWatchContext{RequestAt: time.Now().Add(-reqAgo), GoalDisk: 0}
	w.Fail = func(call string) (int, string) {
		if call == "s3:GetObject instances/i-1/status" {
			if err := os.Remove(filepath.Join(w.Dir, "instances/i-1/disk1/install")); err != nil && !os.IsNotExist(err) {
				t.Fatalf("remove install: %v", err)
			}
			if err := os.WriteFile(statusPath, []byte(statusBody(stays, "disk0", "img1", "")), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(statusPath, statusAt, statusAt); err != nil {
				t.Fatal(err)
			}
		}
		return 0, ""
	}
	r, err, out := pollCall(t, w, fixed, true)
	if err != nil || r.Verdict != workflowWatchPending {
		t.Fatalf("stale install in first list with old SSM must stay pending: %v %+v %q", err, r, out)
	}
	w.Fail = nil
	w.Instances["i-1"].Ping = statusAt.Add(time.Second)
	r, err, out = pollCall(t, w, fixed, true)
	if err != nil || r.Verdict != workflowWatchDone {
		t.Fatalf("refreshed listing and newer SSM must finish memory OS install: %v %+v %q", err, r, out)
	}
}

func TestPollWorkflowMemoryOSDoneAfterInstallClearedDuringSSM(t *testing.T) {
	w := newWorld(t)
	reqAgo := 4 * time.Minute
	w.aged("instances/i-1/boot/disk0", "", reqAgo)
	w.aged("instances/i-1/disk1/install", "", reqAgo)
	w.aged("instances/i-1/status", statusBody(runs, "disk0", "img1", ""), reqAgo-time.Minute)
	w.Instances["i-1"].Ping = time.Now().Add(-10 * time.Minute)
	fixed := &workflowWatchContext{RequestAt: time.Now().Add(-reqAgo), GoalDisk: 0}
	w.Fail = func(call string) (int, string) {
		if call == "ssm:DescribeInstanceInformation" {
			if err := os.Remove(filepath.Join(w.Dir, "instances/i-1/disk1/install")); err != nil && !os.IsNotExist(err) {
				t.Fatalf("remove install: %v", err)
			}
			w.aged("instances/i-1/status", statusBody(stays, "disk0", "img1", ""), 20*time.Second)
		}
		return 0, ""
	}
	r, err, out := pollCall(t, w, fixed, true)
	if err != nil || r.Verdict != workflowWatchPending {
		t.Fatalf("first poll must wait for SSM after memory OS stays: %v %+v %q", err, r, out)
	}
	if strings.Contains(out, "starts") {
		t.Fatalf("must not treat the goal as an OS start: %q", out)
	}
	w.Fail = nil
	w.Instances["i-1"].Ping = time.Now()
	r, err, out = pollCall(t, w, fixed, true)
	if err != nil || r.Verdict != workflowWatchDone {
		t.Fatalf("second poll with fresh SSM must finish: %v %+v %q", err, r, out)
	}
}

func TestPollWorkflowStatusStaysDuringSSM(t *testing.T) {
	w := newWorld(t)
	reqAgo := 30 * time.Minute
	w.aged("instances/i-1/boot/disk1", "", reqAgo)
	w.aged("instances/i-1/status", statusBody(starts, "disk1", "img1", ""), 10*time.Minute)
	w.Instances["i-1"].Ping = time.Now()
	fixed := &workflowWatchContext{RequestAt: time.Now().Add(-reqAgo), GoalDisk: 1}
	w.Fail = func(call string) (int, string) {
		if call == "ssm:DescribeInstanceInformation" {
			w.aged("instances/i-1/status", statusBody(stays, "disk0", "img1", ""), 30*time.Second)
			w.Instances["i-1"].Ping = time.Now()
		}
		return 0, ""
	}
	r, err, out := pollCall(t, w, fixed, true)
	if err != nil || r.Verdict != workflowWatchFailed {
		t.Fatalf("memory OS stays written during SSM must fail watch: %v %+v %q", err, r, out)
	}
	if !strings.Contains(out, "failed:") {
		t.Fatalf("output: %q", out)
	}
}

func TestPollWorkflowWatchSameOSBootSuccess(t *testing.T) {
	w := newWorld(t)
	reqAgo := 30 * time.Minute
	w.aged("instances/i-1/boot/disk1", "", reqAgo)
	w.aged("instances/i-1/status", statusBody(starts, "disk1", "img1", ""), time.Minute)
	w.Instances["i-1"].Ping = time.Now()
	fixed := &workflowWatchContext{RequestAt: time.Now().Add(-reqAgo), GoalDisk: 1}
	r, err, out := pollCall(t, w, fixed, true)
	if err != nil || r.Verdict != workflowWatchDone {
		t.Fatalf("same OS reboot success: %v %+v %q", err, r, out)
	}
}

func TestPollWorkflowWatchPingSameSecondBeforeStatus(t *testing.T) {
	w := newWorld(t)
	req := time.Now().UTC().Add(-30 * time.Minute).Truncate(time.Second)
	w.aged("instances/i-1/boot/disk1", "", time.Since(req))
	statusAt := req.Add(20*time.Minute + 800*time.Millisecond)
	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	path := filepath.Join(w.Dir, "instances/i-1/status")
	if err := os.Chtimes(path, statusAt, statusAt); err != nil {
		t.Fatal(err)
	}
	ssm := statusAt.Add(-300 * time.Millisecond)
	w.Instances["i-1"].Ping = ssm
	ctx := context.Background()
	a, err := openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := a.list(ctx, instanceFile("i-1", ""))
	if err != nil {
		t.Fatal(err)
	}
	files := folders(entries)["i-1"]
	files["status"] = statusAt
	m, deferPending, err := workflowWatchMachine(ctx, a, "i-1", files)
	if err != nil || deferPending {
		t.Fatalf("read=%v defer=%v", err, deferPending)
	}
	watchCtx := workflowWatchContext{RequestAt: req, GoalDisk: 1}
	r := evaluateWorkflowWatch("i-1", m, ssm, watchCtx, &workflowWatchProgress{}, time.Now())
	if r.Verdict == workflowWatchDone {
		t.Fatalf("SSM ping in the same second but before list status time must stay pending: %+v", r)
	}
}

func TestPollWorkflowStatusRelistNewerThanGetDefers(t *testing.T) {
	w := newWorld(t)
	w.aged("instances/i-1/boot/disk1", "", 8*time.Minute)
	w.aged("instances/i-1/status", statusBody(runs, "disk0", "", ""), 7*time.Minute)
	w.Instances["i-1"].Ping = time.Now()
	listN := 0
	w.Fail = func(call string) (int, string) {
		if call == "s3:ListBucket" {
			listN++
			if listN == 2 {
				w.aged("instances/i-1/status", statusBody(starts, "disk1", "img1", ""), 2*time.Second)
			}
		}
		if call == "s3:GetObject instances/i-1/status" {
			w.aged("instances/i-1/status", statusBody(starts, "disk1", "img1", ""), 5*time.Second)
		}
		return 0, ""
	}
	r, err, _ := pollCall(t, w, nil, true)
	if err != nil || r.Verdict != workflowWatchPending {
		t.Fatalf("relist newer than get must defer: %v %+v", err, r)
	}
}

func TestPollWorkflowStatusReplacedBetweenListAndGet(t *testing.T) {
	w := newWorld(t)
	w.aged("instances/i-1/boot/disk1", "", 6*time.Minute)
	w.aged("instances/i-1/status", statusBody(runs, "disk0", "", ""), 5*time.Minute)
	w.Instances["i-1"].Ping = time.Now().Add(-2 * time.Minute)
	w.Fail = func(call string) (int, string) {
		if call == "s3:GetObject instances/i-1/status" {
			w.aged("instances/i-1/status", statusBody(starts, "disk1", "new", ""), time.Minute)
		}
		return 0, ""
	}
	r, err, out := pollCall(t, w, nil, true)
	if err != nil || r.Verdict != workflowWatchPending || strings.Contains(out, "done") {
		t.Fatalf("an SSM ping before the actual status cannot confirm the boot: %v %+v %q", err, r, out)
	}
}

func TestPollWorkflowWatchHandover(t *testing.T) {
	allMarkers := []string{bootDisk0, "disk2/install", "disk2/nextboot"}
	afterNextbootGone := []string{bootDisk0, "disk2/install"}
	tests := []struct {
		name    string
		start   []string
		wantOut []string
	}{
		{
			name:  "all markers",
			start: allMarkers,
			wantOut: []string{
				"the memory OS runs", "disk 2 install is gone", "OS disk 2 is installed", "boot/ says disk2", "done",
			},
		},
		{
			name:    "after nextboot gone",
			start:   afterNextbootGone,
			wantOut: []string{"boot/ says disk2", "done"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			for _, key := range tc.start {
				w.aged("instances/i-1/"+key, "", 5*time.Minute)
			}
			w.aged("instances/i-1/status", statusBody(runs, "disk0", "old", ""), 4*time.Minute)
			w.Instances["i-1"].Ping = time.Now()
			old := workflowPollWait
			t.Cleanup(func() { workflowPollWait = old })
			round := 0
			workflowPollWait = func(context.Context, time.Duration) error {
				round++
				switch round {
				case 1:
					for _, key := range []string{"disk2/nextboot", "disk2/install", bootDisk0} {
						_ = os.Remove(filepath.Join(w.Dir, "instances/i-1", key))
					}
				case 2:
					w.aged("instances/i-1/boot/disk2", "", 2*time.Minute)
					w.aged("instances/i-1/status", statusBody(starts, "disk2", "old", "new"), time.Minute)
					w.Instances["i-1"].Ping = time.Now()
				default:
					t.Fatal("watch did not finish")
				}
				return nil
			}
			r, err, out := pollCall(t, w, nil, false)
			if err != nil || r.Verdict != workflowWatchDone || round != 2 {
				t.Fatalf("handover: %v %+v %q", err, r, out)
			}
			for _, line := range tc.wantOut {
				if strings.Count(out, line) != 1 {
					t.Errorf("want %q once in %q", line, out)
				}
			}
		})
	}
}

func TestPollWorkflowWatchHandoverGapPending(t *testing.T) {
	w := newWorld(t)
	w.aged("instances/i-1/status", statusBody(runs, "disk0", "old", ""), time.Minute)
	w.Instances["i-1"].Ping = time.Now()
	r, err, _ := pollCall(t, w, nil, true)
	if err != nil {
		t.Fatalf("handover gap must not exit 2: %v", err)
	}
	if r.Verdict != workflowWatchPending {
		t.Fatalf("verdict %v", r.Verdict)
	}
}

func TestPollWorkflowWatchHandoverFailedNoMarkersOnce(t *testing.T) {
	w := newWorld(t)
	body := statusBody(stays, "disk0", "img1", "img2-new") + statusLineHandoverFailed + "\nboot/disk2 PUT failed\n"
	w.aged("instances/i-1/status", body, 10*time.Minute)
	w.Instances["i-1"].Ping = time.Now()
	r, err, out := pollCall(t, w, nil, true)
	if err != nil {
		t.Fatalf("handover failed bare must not infer-error: %v", err)
	}
	if r.Verdict != workflowWatchFailed || r.Reason == "" {
		t.Fatalf("want failed %+v", r)
	}
	if !strings.Contains(out, "failed:") || !strings.Contains(out, "could not be booted") {
		t.Fatalf("output: %q", out)
	}
}

func TestPollWorkflowWatchHandoverGapRunsHearTimeout(t *testing.T) {
	w := newWorld(t)
	statusAge := 11 * time.Minute
	w.aged("instances/i-1/status", statusBody(runs, "disk0", "old", "new"), statusAge)
	w.Instances["i-1"].Ping = time.Now()
	r, err, out := pollCall(t, w, nil, true)
	if err != nil {
		t.Fatalf("stalled handover gap must not infer-error: %v", err)
	}
	if r.Verdict != workflowWatchFailed || !strings.Contains(r.Reason, "10 minutes") {
		t.Fatalf("want hear timeout %+v %q", r, out)
	}
}

func TestPollWorkflowStatusSameSecondETagDefers(t *testing.T) {
	w := newWorld(t)
	w.aged("instances/i-1/boot/disk1", "", 6*time.Minute)
	w.aged("instances/i-1/status", statusBody(runs, "disk0", "", ""), 5*time.Minute)
	w.Instances["i-1"].Ping = time.Now()
	listN := 0
	w.Fail = func(call string) (int, string) {
		if call == "s3:ListBucket" {
			listN++
			if listN == 2 {
				w.aged("instances/i-1/status", statusBody(starts, "disk1", "img1", ""), 5*time.Second)
			}
		}
		if call == "s3:GetObject instances/i-1/status" {
			w.aged("instances/i-1/status", statusBody(stays, "disk0", "img1", ""), 5*time.Second)
		}
		return 0, ""
	}
	r, err, out := pollCall(t, w, &workflowWatchContext{RequestAt: time.Now().Add(-8 * time.Minute), GoalDisk: 1}, true)
	if err != nil || r.Verdict != workflowWatchPending || strings.Contains(out, "failed:") {
		t.Fatalf("same-second status replacement must defer: %v %+v %q", err, r, out)
	}
}

func TestPollWorkflowWatchGoalDisk2HandoffNoStarts(t *testing.T) {
	w := newWorld(t)
	reqAgo := 25 * time.Minute
	boot2Ago := 11 * time.Minute
	runsAgo := 12 * time.Minute
	w.aged("instances/i-1/status", statusBody(runs, "disk0", "img1", "img2"), runsAgo)
	w.aged("instances/i-1/boot/disk2", "", boot2Ago)
	req := time.Now().Add(-reqAgo)
	fixed := &workflowWatchContext{RequestAt: req, GoalDisk: 2}
	w.Instances["i-1"].Ping = time.Now().Add(-30 * time.Second)
	after := time.Now()
	r, err, out := roundCall(t, w, fixed, &workflowWatchProgress{}, &workflowWatchSeen{}, after)
	if err != nil || r.Verdict != workflowWatchFailed || !strings.Contains(out, "failed:") {
		t.Fatalf("continuous watch after handoff without starts: %v %+v %q", err, r, out)
	}
	r, err, _ = pollCall(t, w, fixed, true)
	if err != nil || r.Verdict != workflowWatchFailed {
		t.Fatalf("watch --once after handoff without starts: %v %+v", err, r)
	}
}

func TestPollWorkflowWatchBadBootStillErrors(t *testing.T) {
	w := newWorld(t)
	w.aged("instances/i-1/boot/disk1", "", 5*time.Minute)
	w.aged("instances/i-1/boot/disk2", "", 5*time.Minute)
	w.aged("instances/i-1/status", statusBody(runs, "disk0", "", ""), time.Minute)
	w.Instances["i-1"].Ping = time.Now()
	_, err, _ := pollCall(t, w, nil, true)
	if err == nil {
		t.Fatal("want infer/classify error with conflicting boot markers")
	}
}
