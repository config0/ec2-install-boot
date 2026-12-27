//go:build !stage1

package main

import (
	"errors"
	"io"
	"maps"
	"strings"
	"testing"
	"time"
)

func (w *world) cliExit(line string) int {
	w.t.Helper()
	before := w.bucket()
	w.Calls()
	err := run(strings.Fields(line), io.Discard)
	if after := w.bucket(); !maps.Equal(before, after) {
		w.t.Errorf("%s changed the bucket", line)
	}
	for _, call := range w.Calls() {
		if strings.HasPrefix(call, "ec2:RebootInstances") || strings.HasPrefix(call, "s3:PutObject") || strings.HasPrefix(call, "s3:DeleteObject") {
			w.t.Errorf("%s must not write or reboot: %s", line, call)
		}
	}
	return cliExitCode(err)
}

func TestCLIExitCodeUnreachable(t *testing.T) {
	t.Parallel()
	if cliExitCode(unreachableError{error: errBrokeOff}) != exitUnreachable {
		t.Fatalf("want %d", exitUnreachable)
	}
}

func TestCLIExitCodeWorkflowWatch(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err  error
		want int
	}{
		{nil, 0},
		{workflowWatchExit{code: 3}, 3},
		{workflowWatchExit{code: 2, err: errBrokeOff}, 2},
		{errors.New("nope"), 1},
	}
	for _, tc := range cases {
		if got := cliExitCode(tc.err); got != tc.want {
			t.Fatalf("%v: got %d want %d", tc.err, got, tc.want)
		}
	}
}

func TestWorkflowWatchDispatchOnceExits(t *testing.T) {
	reqAgo := 30 * time.Minute
	t.Run("done", func(t *testing.T) {
		w := newWorld(t)
		w.aged("instances/i-1/boot/disk1", "", reqAgo)
		w.aged("instances/i-1/status", statusBody(starts, "disk1", "img1", ""), 10*time.Minute)
		w.Instances["i-1"].Ping = time.Now()
		if got := w.cliExit("workflow watch i-1 --once"); got != 0 {
			t.Fatalf("exit %d want 0", got)
		}
	})
	t.Run("failed", func(t *testing.T) {
		w := newWorld(t)
		w.aged("instances/i-1/boot/disk1", "", reqAgo)
		w.aged("instances/i-1/status", statusBody(stays, "disk0", "img1", ""), 10*time.Minute)
		w.Instances["i-1"].Ping = time.Now()
		if got := w.cliExit("workflow watch i-1 --once"); got != 1 {
			t.Fatalf("exit %d want 1", got)
		}
	})
	t.Run("pending", func(t *testing.T) {
		w := newWorld(t)
		w.aged("instances/i-1/boot/disk1", "", 2*time.Minute)
		w.Instances["i-1"].Ping = time.Now()
		if got := w.cliExit("workflow watch i-1 --once"); got != 3 {
			t.Fatalf("exit %d want 3", got)
		}
	})
	t.Run("could not look list", func(t *testing.T) {
		w := newWorld(t)
		w.write("instances/i-1/boot/disk1", "")
		w.Fail = func(call string) (int, string) {
			if call == "s3:ListBucket" {
				return 403, "AccessDenied"
			}
			return 0, ""
		}
		if got := w.cliExit("workflow watch i-1 --once"); got != 2 {
			t.Fatalf("exit %d want 2", got)
		}
	})
	t.Run("no bucket", func(t *testing.T) {
		w := newWorld(t)
		t.Setenv("EC2_INSTALL_BOOT_BUCKET", "")
		if got := w.cliExit("workflow watch i-1 --once"); got != 2 {
			t.Fatalf("exit %d want 2 without bucket", got)
		}
	})
}

func TestWorkflowWatchOnceMemoryStaysBootDisk0(t *testing.T) {
	reqAgo := 30 * time.Minute
	statusAgo := 10 * time.Minute
	t.Run("intentional stays done", func(t *testing.T) {
		w := newWorld(t)
		w.aged("instances/i-1/boot/disk0", "", reqAgo)
		w.aged("instances/i-1/status", statusBody(stays, "disk0", "img1", "")+"hold wins\n", statusAgo)
		w.Instances["i-1"].Ping = time.Now()
		if got := w.cliExit("workflow watch i-1 --once"); got != 0 {
			t.Fatalf("exit %d want 0", got)
		}
	})
	t.Run("handover failed stays", func(t *testing.T) {
		w := newWorld(t)
		w.aged("instances/i-1/boot/disk0", "", reqAgo)
		body := statusBody(stays, "disk0", "img1", "") + statusLineHandoverFailed + "\njournal tail\n"
		w.aged("instances/i-1/status", body, statusAgo)
		w.Instances["i-1"].Ping = time.Now()
		if got := w.cliExit("workflow watch i-1 --once"); got != 1 {
			t.Fatalf("exit %d want 1", got)
		}
	})
	t.Run("handover failed no markers", func(t *testing.T) {
		w := newWorld(t)
		body := statusBody(stays, "disk0", "img1", "img2-new") + statusLineHandoverFailed + "\nboot/disk2 PUT failed\n"
		w.aged("instances/i-1/status", body, statusAgo)
		w.Instances["i-1"].Ping = time.Now()
		if got := w.cliExit("workflow watch i-1 --once"); got != 1 {
			t.Fatalf("exit %d want 1", got)
		}
	})
}

func TestWorkflowWatchDispatchArgs(t *testing.T) {
	w := newWorld(t)
	w.refused("workflow watch i-1 i-1", "wrong number of arguments")
	w.refused("workflow watch i-1 i-2", "wrong number of arguments")
	w.refused("workflow watch", "wrong number of arguments")
	w.refused("workflow watch not-an-id", "not a valid instance ID")
}
