//go:build !stage1

package main

import (
	"maps"
	"strings"
	"testing"
	"time"
)

func TestWorkflowAdviceDispatch(t *testing.T) {
	w := newWorld(t)
	w.refused("workflow", "wrong number of arguments")
	w.refused("workflow not-an-id", "not a valid instance ID")
}

func TestWorkflowAdviceNoWrites(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	before := w.bucket()
	w.Calls()
	w.ok("workflow i-1", "img1", "commands that make sense")
	if !maps.Equal(before, w.bucket()) {
		t.Fatal("advice changed the bucket")
	}
	for _, call := range w.Calls() {
		if strings.HasPrefix(call, "ec2:Reboot") || strings.HasPrefix(call, "s3:Put") || strings.HasPrefix(call, "s3:Delete") {
			t.Fatalf("unexpected write: %s", call)
		}
	}
}

func TestWorkflowAdviceStandbyEnrollment(t *testing.T) {
	w := standbyWorld(t)
	report := statusBody(stays, "disk0", "", "")
	w.aged("instances/i-1/status", report, time.Minute)
	w.ok("standby enroll i-1 --yes")
	check := func(want ...string) string {
		t.Helper()
		before := w.bucket()
		w.Calls()
		out := w.ok("workflow i-1", want...)
		if calls := w.Calls(); len(calls) != 0 || !maps.Equal(before, w.bucket()) {
			t.Fatalf("advice changed the bucket or rebooted: %v", calls)
		}
		for _, cmd := range []string{"workflow repair", "workflow resume", "clear-hold", "standby assign"} {
			if strings.Contains(out, cmd) {
				t.Errorf("unexpected %s in standby advice: %s", cmd, out)
			}
		}
		return out
	}
	check("newer than the standby hold", "through EC2", "standby list", "READY")

	// The memory OS can send the same report again after seeing the hold.
	w.aged("instances/i-1/status", report, -time.Second)
	if out := check("standby is ready", "standby list"); strings.Contains(out, "reboot") {
		t.Fatalf("ready standby needs no reboot: %s", out)
	}

	w.ok("instance hold i-1")
	if out := check("emergency hold"); strings.Contains(out, "standby is ready") || strings.Contains(out, "reboot") {
		t.Fatalf("unsafe emergency hold advice: %s", out)
	}
}

func TestWorkflowAdviceFirstInstallPending(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/prepare", "")
	w.write("instances/i-1/boot/disk0", "")
	w.write("instances/i-1/disk1/install", "")
	w.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
	out := w.ok("workflow i-1", "Wait for the memory OS")
	if strings.Contains(out, "workflow repair") || strings.Contains(out, "reboot") {
		t.Fatalf("advice could interrupt the first install: %s", out)
	}
}

func TestWorkflowAdviceStopped(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].State = "stopped"
	out := w.ok("workflow i-1", "start-instances")
	if strings.Contains(out, "workflow setup") {
		t.Fatalf("stopped instance should not list mutating workflows without start: %q", out)
	}
}

func TestWorkflowAdviceAmbiguousDeploy(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(runs, "disk0", "a", "b"))
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	out := w.ok("workflow i-1", "workflow deploy i-1 --disk 1", "workflow deploy i-1 --disk 2")
	if !strings.Contains(out, "memory OS runs") {
		t.Fatalf("want memory OS line: %q", out)
	}
}

func TestWorkflowAdviceNoStatus(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/boot/disk1", "")
	out := w.ok("workflow i-1", "not known yet", "unknown", "workflow repair i-1")
	if strings.Contains(out, "workflow resume") || strings.Contains(out, "workflow setup") || strings.Contains(out, "workflow deploy") {
		t.Fatalf("without status do not recommend a wipe: %q", out)
	}
}

func TestWorkflowAdviceHold(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/hold", "")
	w.write("instances/i-1/status", statusBody(stays, "disk0", "old", "new"))
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	out := w.ok("workflow i-1", "hold is set", "workflow resume i-1", "workflow boot i-1 --disk 1")
	if !strings.Contains(out, "workflow boot i-1 --disk 2") {
		t.Fatalf("want both boot lines with hold: %q", out)
	}
}

func TestWorkflowRepairFollowUpNoWait(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	out := w.ok("workflow repair i-1 --no-wait", "After watch succeeds", "start-session", "workflow resume i-1")
	if strings.Contains(out, " --yes") {
		t.Fatalf("repair follow-up must not suggest blind --yes: %q", out)
	}
}

func TestSayWorkflowRepairFollowUp(t *testing.T) {
	var out strings.Builder
	sayWorkflowRepairFollowUp(&call{out: &out}, "i-1")
	text := out.String()
	for _, want := range []string{"start-session --target i-1", "DISK1", "DISK2", "ro,noload", "workflow boot i-1 --disk N",
		"workflow deploy i-1 --disk N", "workflow resume i-1"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "broken") {
		t.Fatalf("must not name which disk broke: %q", text)
	}
}

func TestWorkflowAdviceDetachedDisk(t *testing.T) {
	w := newWorld(t)
	w.write(ownDisk2, "DEFINITION=default\n")
	w.write("instances/i-1/status", statusBody(stays, "disk0", "img1", "old"))
	w.write("instances/i-1/disk1/install", "")
	out := w.ok("workflow i-1", "disk 2: not attached", "workflow resume i-1")
	if strings.Contains(out, "--disk 2") {
		t.Fatalf("a settings file cannot make disk 2 available: %s", out)
	}
}

func TestWorkflowAdviceRunsRequestedBootDisk1Uncertain(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.aged("instances/i-1/status", statusBody(runs, "disk0", "a", "b"), 2*time.Hour)
	w.aged("instances/i-1/boot/disk1", "", time.Hour)
	out := w.ok("workflow i-1", "uncertain", "last status is runs")
	if strings.Contains(out, "the memory OS runs") {
		t.Fatalf("must not assert memory OS runs when boot/disk1 makes the OS uncertain: %s", out)
	}
}

func TestWorkflowAdviceStartsNewerBootMarkerUncertain(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.aged("instances/i-1/status", statusBody(starts, "disk1", "a", "b"), 2*time.Hour)
	w.aged("instances/i-1/boot/disk1", "", time.Hour)
	out := w.ok("workflow i-1", "uncertain", "last status is starts")
	if strings.Contains(out, "disk1 runs") {
		t.Fatalf("must not assert disk1 runs with a newer boot marker: %s", out)
	}
}

func TestWorkflowAdviceStartsNewerDifferentBootMarkerUncertain(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.aged("instances/i-1/status", statusBody(starts, "disk1", "a", "b"), 2*time.Hour)
	w.aged("instances/i-1/boot/disk2", "", time.Hour)
	out := w.ok("workflow i-1", "uncertain", "last status is starts")
	if strings.Contains(out, "disk1 runs") {
		t.Fatalf("must not assert disk1 runs with a newer boot/disk2: %s", out)
	}
}

func TestWorkflowAdviceInvalidRequest(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/boot/disk1", "")
	w.write("instances/i-1/boot/disk2", "")
	w.write("instances/i-1/status", statusBody(stays, "disk0", "img1", ""))
	out := w.ok("workflow i-1", "more than one file")
	if strings.Contains(out, "next boot from S3") {
		t.Fatalf("guessed which disk boots from an invalid request: %s", out)
	}
}
