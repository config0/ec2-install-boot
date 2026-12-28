//go:build !stage1

package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

func startWorkflowCall(t *testing.T, w *world, action string, fn func(*call)) (workflowPlan, time.Time, string, error) {
	t.Helper()
	ctx := context.Background()
	a, err := openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	c := &call{
		account: a,
		out:     &buf,
		args:    []string{"i-1"},
		typed:   "ec2-install-boot workflow " + action + " i-1",
	}
	if fn != nil {
		fn(c)
	}
	plan, when, err := c.startWorkflow(ctx, action)
	return plan, when, buf.String(), err
}

func TestStartWorkflowImplicitDeployStaleStatusNoWriteEvenWithYes(t *testing.T) {
	w := newWorld(t)
	w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.aged("instances/i-1/status", statusBody(starts, "disk1", "a", "b"), 2*time.Hour)
	w.write("instances/i-1/boot/disk2", "")

	_, _, _, err := startWorkflowCall(t, w, "deploy", func(c *call) { c.yes = true })
	if err == nil || !strings.Contains(err.Error(), "pick a disk") {
		t.Fatalf("want implicit refusal with --yes, got %v", err)
	}
	for _, c := range w.Calls() {
		if strings.HasPrefix(c, "s3:PutObject") || strings.HasPrefix(c, "ec2:RebootInstances") {
			t.Fatalf("ambiguous deploy must not write or reboot: %v", w.Calls())
		}
	}
}

func TestStartWorkflowImplicitDeployOutOfSyncMarkerNoWriteEvenWithYes(t *testing.T) {
	for _, tc := range []struct {
		name string
		key  string
	}{
		{"queued boot disk0", "instances/i-1/boot/disk0"},
		{"newer matching boot disk1", "instances/i-1/boot/disk1"},
		{"newer hold sole marker", "instances/i-1/hold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
			w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
			w.aged("instances/i-1/status", statusBody(starts, "disk1", "a", "b"), 2*time.Hour)
			w.write(tc.key, "")

			_, _, _, err := startWorkflowCall(t, w, "deploy", func(c *call) { c.yes = true })
			if err == nil || !strings.Contains(err.Error(), "pick a disk") {
				t.Fatalf("want implicit refusal with --yes, got %v", err)
			}
			for _, c := range w.Calls() {
				if strings.HasPrefix(c, "s3:PutObject") || strings.HasPrefix(c, "s3:DeleteObject") || strings.HasPrefix(c, "ec2:RebootInstances") {
					t.Fatalf("out-of-sync implicit deploy must not write, delete or reboot: %v", w.Calls())
				}
			}
		})
	}
}

func TestStartWorkflowDeployExplicitDisk2UncertainRunNoWriteWithoutYes(t *testing.T) {
	w := newWorld(t)
	w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.aged("instances/i-1/status", statusBody(starts, "disk1", "a", "b"), 2*time.Hour)
	w.write("instances/i-1/boot/disk1", "")

	_, _, _, err := startWorkflowCall(t, w, "deploy", func(c *call) {
		c.disk = 2
		c.diskGiven = true
	})
	var r refusal
	if !errors.As(err, &r) || !r.yes {
		t.Fatalf("want --yes refusal, got %v", err)
	}
	for _, c := range w.Calls() {
		if strings.HasPrefix(c, "s3:PutObject") || strings.HasPrefix(c, "s3:DeleteObject") || strings.HasPrefix(c, "ec2:RebootInstances") {
			t.Fatalf("uncertain deploy must not write or reboot without --yes: %v", w.Calls())
		}
	}
}

func TestStartWorkflowImplicitDeployRefused(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(runs, "disk0", "a", "b"))
	w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")

	_, _, _, err := startWorkflowCall(t, w, "deploy", nil)
	if err == nil || !strings.Contains(err.Error(), "pick a disk") {
		t.Fatalf("want implicit deploy refusal, got %v", err)
	}
	for _, c := range w.Calls() {
		if strings.HasPrefix(c, "s3:PutObject") {
			t.Fatalf("implicit deploy must not write: %v", w.Calls())
		}
	}
}

func TestWorkflowSetupAfterRepairRequiresConfirmation(t *testing.T) {
	for _, tc := range []struct{ name, deny string }{
		{"verified", ""},
		{"cannot read claim", "used/i-1"},
		{"cannot read assignment", guestAssignment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
			w.aged("instances/i-1/boot/disk2", "", time.Hour)
			w.write("instances/i-1/status", statusBody(starts, "disk2", "img1", "img2"))
			w.ok("workflow repair i-1 --no-wait")
			// Make the new report strictly newer so timestamp uncertainty
			// cannot be the reason setup requires confirmation.
			w.aged("instances/i-1/hold", w.bucket()["instances/i-1/hold"], time.Minute)
			t.Run("memory OS under hold", func(t *testing.T) {
				withInstanceRole(t)
				old := journal
				journal = func(context.Context) ([]byte, error) { return nil, nil }
				t.Cleanup(func() { journal = old })
				if tc.deny == "" {
					w.ok("self show", "ROLE_ID=role-web\nHOLD=yes\n")
				} else {
					w.Fail = func(call string) (int, string) {
						if call == "s3:GetObject "+tc.deny {
							return 403, "AccessDenied"
						}
						return 0, ""
					}
					defer func() { w.Fail = nil }()
					w.ok("self show", "ROLE_ID=\nHOLD=yes\nBOOT=disk0\n", "AccessDenied", tc.deny, "DISK1_INSTALL=no", "DISK2_INSTALL=no")
				}
				w.ok("self status stays")
			})

			w.Calls()
			w.fails("workflow setup i-1 --no-wait", "disk 1 has img1", "disk 2 has img2", "--yes")
			if calls := w.Calls(); len(calls) != 0 {
				t.Fatalf("unconfirmed setup after repair wrote or rebooted: %v", calls)
			}
			w.ok("workflow resume i-1 --no-wait")
			w.has("instances/i-1/hold", false)
			w.has("instances/i-1/boot/disk2", true)
		})
	}
}

func TestWorkflowSetupCannotAssumeHeldDisksAreEmpty(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.aged("instances/i-1/hold", "hold token", time.Minute)
	w.write("instances/i-1/status", statusBody(stays, "disk0", "", ""))
	w.refused("workflow setup i-1 --no-wait", "disk 1 contents are unknown", "disk 2 contents are unknown", "--yes")
}

func TestWorkflowSetupFreshDisksWithoutConfirmation(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.workflowNoWait("workflow setup i-1 --no-wait")
	w.has("instances/i-1/disk1/install", true)
	w.has("instances/i-1/disk2/install", true)
	w.has("instances/i-1/disk1/nextboot", true)
}

func TestStartWorkflowSetupReplacesBrokenDefinition(t *testing.T) {
	w := newWorld(t)
	w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
	w.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
	w.write(ownDisk2, "STAGE1_IMAGE=x\nSTAGE2_IMAGE=y\nbroken\n")
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")

	_, when, out, err := startWorkflowCall(t, w, "setup", func(c *call) {
		c.definition = "web"
		c.yes = true
	})
	if err != nil {
		t.Fatal(err)
	}
	if when.IsZero() {
		t.Fatal("want request time")
	}
	if !strings.Contains(out, "drops") || !strings.Contains(out, "disk 2") {
		t.Fatalf("want dropped-key message, got %q", out)
	}
	w.has(ownDisk2, true)
	if got := w.bucket()[ownDisk2]; got != "DEFINITION=web\n" {
		t.Fatalf("disk2 definition: %q", got)
	}
}

func TestStartWorkflowDeployNoWriteOnConfirmRefusal(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
	w.write(ownDisk1, "DEFINITION=web\n")

	_, _, out, err := startWorkflowCall(t, w, "deploy", func(c *call) {
		c.disk = 1
		c.diskGiven = true
	})
	var r refusal
	if !errors.As(err, &r) || !r.yes {
		t.Fatalf("want yes refusal, got %v", err)
	}
	if !strings.Contains(out, "wipes") && !strings.Contains(out, "runs now") {
		t.Fatalf("preview should name the wipe, got %q", out)
	}
	for _, c := range w.Calls() {
		if strings.HasPrefix(c, "s3:PutObject") || strings.HasPrefix(c, "ec2:RebootInstances") {
			t.Fatalf("confirm refusal must write nothing: %v", w.Calls())
		}
	}
}

func TestStartWorkflowRepairHoldOnlyBrokenRequest(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/boot/disk1", "")
	w.write("instances/i-1/boot/disk2", "")
	w.write("instances/i-1/status", statusBody(runs, "disk0", "img1", ""))
	w.write(ownDisk1, "garbage\n")
	w.Fail = func(call string) (int, string) {
		if call == "s3:GetObject "+ownDisk1 {
			return 403, "AccessDenied"
		}
		return 0, ""
	}

	_, when, _, err := startWorkflowCall(t, w, "repair", nil)
	if err != nil {
		t.Fatal(err)
	}
	if when.IsZero() {
		t.Fatal("timestamp")
	}
	got := s3MutationCalls(w.Calls())
	if len(got) != 1 || got[0] != "s3:PutObject instances/i-1/hold" {
		t.Fatalf("repair must touch hold only: %v", got)
	}
	w.has("instances/i-1/boot/disk1", true)
	w.has("instances/i-1/boot/disk2", true)
}

func TestStartWorkflowPartialRetryAfterDefinitionWrite(t *testing.T) {
	w := newWorld(t)
	w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
	w.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
	w.write(ownDisk1, "STAGE1_IMAGE=x\n")
	w.Fail = func(call string) (int, string) {
		if call == "s3:PutObject "+ownDisk1 {
			w.write(ownDisk1, "STAGE1_IMAGE=changed\n")
		}
		return 0, ""
	}

	_, _, _, err := startWorkflowCall(t, w, "setup", func(c *call) {
		c.definition = "web"
		c.yes = true
	})
	if err == nil || !strings.Contains(err.Error(), "somebody else changed") {
		t.Fatalf("want definition conflict without boot write: %v", err)
	}
	w.has("instances/i-1/disk1/install", false)
	if len(ec2RebootCalls(w.Calls())) != 0 {
		t.Fatalf("conflict must not reboot: %v", w.Calls())
	}
}

func TestStartWorkflowResumeRefreshesBoot(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	w.write("instances/i-1/boot/disk1", "")
	w.aged("instances/i-1/boot/disk1", "", time.Hour)

	_, when, _, err := startWorkflowCall(t, w, "resume", nil)
	if err != nil {
		t.Fatal(err)
	}
	if when.IsZero() {
		t.Fatal("timestamp")
	}
}

func TestStartWorkflowResumeOnlyUnfinishedDisk(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.write("instances/i-1/status", statusBody(stays, "disk0", w.two, ""))
	w.write("instances/i-1/disk2/install", "")
	w.write("instances/i-1/disk1/nextboot", "")
	w.write("instances/i-1/boot/disk0", "")
	plan, when, _, err := startWorkflowCall(t, w, "resume", func(c *call) { c.yes = true })
	if err != nil || when.IsZero() || plan.ExpectedGoalDisk != 1 {
		t.Fatalf("resume failed: %+v %v", plan, err)
	}
	w.has("instances/i-1/disk1/install", false)
	w.has("instances/i-1/disk2/install", true)
	w.has("instances/i-1/disk1/nextboot", true)
	w.rebooted("partial retry", "i-1")
}

func TestStartWorkflowMissingPreviewImage(t *testing.T) {
	w := newWorld(t)
	w.write("definitions/next/definition.env", "STAGE2_IMAGE="+w.two+"missing\n")
	_, _, _, err := startWorkflowCall(t, w, "deploy", func(c *call) {
		c.definition = "next"
		c.yes = true
	})
	if err == nil || !strings.Contains(err.Error(), w.two+"missing") {
		t.Fatalf("want missing image refusal: %v", err)
	}
	if calls := w.Calls(); len(calls) != 0 {
		t.Fatalf("unexpected writes or reboots: %v", calls)
	}
}
