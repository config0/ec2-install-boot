//go:build !stage1

package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func (w *world) workflowNoWait(line string, want ...string) {
	w.t.Helper()
	w.Calls()
	// Calls() records writes only. Check SSM reads in the request handler.
	w.Fail = func(call string) (int, string) {
		if strings.HasPrefix(call, "ssm:") {
			w.t.Errorf("%s must not call SSM: %s", line, call)
			return 403, "AccessDenied"
		}
		return 0, ""
	}
	out := w.ok(line, want...)
	reboots := 0
	for _, call := range w.Calls() {
		if strings.HasPrefix(call, "ec2:RebootInstances ") {
			if call != "ec2:RebootInstances i-1" {
				w.t.Fatalf("unexpected reboot: %s", call)
			}
			reboots++
		}
	}
	if reboots != 1 {
		w.t.Fatalf("%s rebooted %d times", line, reboots)
	}
	if !strings.Contains(out, "workflow watch i-1") {
		w.t.Fatalf("%s: want follow hint, got %q", line, out)
	}
}

func TestWorkflowCLIDispatchArgs(t *testing.T) {
	w := newWorld(t)
	w.refused("workflow setup", "wrong number of arguments")
	w.refused("workflow setup i-1 i-2", "wrong number of arguments")
	w.refused("workflow setup not-an-id", "not a valid instance ID")
	w.refused("workflow boot i-1", "needs --disk")
	w.refused("workflow boot i-1 --disk 9", "--disk must be 0, 1 or 2")
	w.refused("workflow boot i-1 --disk 1 --disk 2", "give --disk only once")
	w.refused("workflow boot i-1 --disk 1 --reboot", "flag provided but not defined")
	w.refused("workflow deploy i-1 --disk 0", "--disk must be 1 or 2")
	w.refused("workflow deploy i-1 --boot 0", "--boot must be 1 or 2")
	w.refused("workflow repair i-1 --yes", "flag provided but not defined")
	w.refused("workflow setup i-1 --definition=", "needs a name")
	w.refused("workflow setup i-1 --definition a/b", "not a valid definition name")
	w.refused("workflow setup i-1 --definition web --definition web", "give --definition only once")
}

func TestWorkflowCLIDispatchImplicitDeployRefused(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(runs, "disk0", "a", "b"))
	w.write("definitions/web/definition.env", "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\n")
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.refused("workflow deploy i-1 --yes", "pick a disk")
}

func TestWorkflowCLINoWait(t *testing.T) {
	t.Run("setup", func(t *testing.T) {
		w := newWorld(t)
		w.write("definitions/web/definition.env", "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\n")
		w.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
		w.workflowNoWait("workflow setup i-1 --yes --no-wait", "disk 2 is not attached")
	})

	t.Run("boot", func(t *testing.T) {
		w := newWorld(t)
		w.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
		w.write("instances/i-1/disk1/install", "")
		w.workflowNoWait("workflow boot i-1 --disk 0 --no-wait")
	})

	t.Run("deploy", func(t *testing.T) {
		w := newWorld(t)
		w.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
		w.write("definitions/web/definition.env", "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\n")
		w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
		w.write("instances/i-1/status", statusBody(starts, "disk1", "running", ""))
		w.workflowNoWait("workflow deploy i-1 --definition web --boot 1 --no-wait")
		w.has("instances/i-1/disk2/install", true)
		w.has("instances/i-1/disk1/install", false)
		w.has("instances/i-1/disk1/nextboot", true)
		if got := w.bucket()[ownDisk2]; got != "DEFINITION=web\n" {
			t.Fatalf("disk 2 settings: %q", got)
		}
	})

	t.Run("repair", func(t *testing.T) {
		w := newWorld(t)
		w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
		w.workflowNoWait("workflow repair i-1 --no-wait", "hold")
	})

	t.Run("resume", func(t *testing.T) {
		w := newWorld(t)
		w.write("instances/i-1/hold", "")
		w.write("instances/i-1/status", statusBody(stays, "disk0", "img1", ""))
		w.write("instances/i-1/boot/disk1", "")
		w.workflowNoWait("workflow resume i-1 --no-wait")
	})
}

func TestWorkflowCLIWaitDeniedSSM(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	w.Fail = func(call string) (int, string) {
		if call == "ssm:DescribeInstanceInformation" {
			return 403, "AccessDenied"
		}
		return 0, ""
	}
	w.Calls()
	w.fails("workflow repair i-1", "AccessDenied")
	w.rebooted("workflow repair i-1", "i-1")
}

func TestWorkflowCLIBootWaitsForChosenDisk(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.Instances["i-1"].Ping = time.Now().Add(3 * time.Minute)
	w.aged("instances/i-1/status", statusBody(starts, "disk1", "old", "new"), time.Minute)
	old := workflowPollWait
	t.Cleanup(func() { workflowPollWait = old })
	polls := 0
	workflowPollWait = func(context.Context, time.Duration) error {
		polls++
		switch polls {
		case 1:
			w.aged("instances/i-1/status", statusBody(starts, "disk1", "old", "new"), -time.Minute)
		case 2:
			w.aged("instances/i-1/status", statusBody(starts, "disk2", "old", "new"), -2*time.Minute)
		default:
			t.Fatal("still waiting after SSM confirmed disk 2")
		}
		return nil
	}
	const line = "workflow boot i-1 --disk 2"
	w.ok(line, "done")
	w.rebooted(line, "i-1")
	if polls != 2 {
		t.Fatalf("accepted the wrong disk after %d waits", polls)
	}
}
