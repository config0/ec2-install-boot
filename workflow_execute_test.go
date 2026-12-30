//go:build !stage1

package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

func workflowExecuteCall(t *testing.T, w *world, plan workflowPlan, prep workflowDefinitionPrep, yes bool) (time.Time, error) {
	t.Helper()
	ctx, a, m := operatorMachine(t, w)
	c := &call{account: a, out: io.Discard, yes: yes}
	return c.executeWorkflowPlan(ctx, m, plan, prep)
}

func s3MutationCalls(calls []string) []string {
	var got []string
	for _, c := range calls {
		if strings.HasPrefix(c, "s3:PutObject") || strings.HasPrefix(c, "s3:DeleteObject") {
			got = append(got, c)
		}
	}
	return got
}

func ec2RebootCalls(calls []string) []string {
	var got []string
	for _, c := range calls {
		if c == "ec2:RebootInstances i-1" {
			got = append(got, c)
		}
	}
	return got
}

func TestExecuteWorkflowDefinitionBeforeBoot(t *testing.T) {
	w := newWorld(t)
	w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
	w.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
	ctx, a, m := operatorMachine(t, w)
	prep, err := a.prepareWorkflowDefinition(ctx, m, 1, "web")
	if err != nil {
		t.Fatal(err)
	}
	plan := planWorkflowSetup(ctx, m, workflowSetupInput{Yes: true}, a.evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("plan: %s", plan.Refusal)
	}
	plan.Request.pairs = testPairs(w)
	w.Calls()
	when, err := (&call{account: a, out: io.Discard, yes: true}).executeWorkflowPlan(ctx, m, plan, prep)
	if err != nil {
		t.Fatal(err)
	}
	if when.IsZero() {
		t.Fatal("want request timestamp")
	}
	got := s3MutationCalls(w.Calls())
	defIdx, bootIdx := -1, -1
	for i, c := range got {
		if c == "s3:PutObject "+ownDisk1 {
			defIdx = i
		}
		if c == "s3:PutObject instances/i-1/boot/disk0" {
			bootIdx = i
		}
	}
	if defIdx < 0 || bootIdx < 0 || defIdx >= bootIdx {
		t.Fatalf("definition must be written before boot markers: %v", got)
	}
}

func TestExecuteWorkflowResumeBootRefresh(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	w.write("instances/i-1/boot/disk1", "")
	w.aged("instances/i-1/boot/disk1", "", time.Hour)
	ctx, a, m := operatorMachine(t, w)
	plan := planWorkflowResume(ctx, m, false, a.evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("plan: %s", plan.Refusal)
	}
	w.Calls()
	when, err := (&call{account: a, out: io.Discard}).executeWorkflowPlan(ctx, m, plan, workflowDefinitionPrep{})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := a.list(ctx, instanceFile(m.id, "boot/"))
	if err != nil || len(entries) != 1 || !when.Equal(entries[0].modified) || !when.After(m.files[bootDisk1]) {
		t.Fatalf("expected the refreshed boot time from S3, got %v, entries %v, error %v", when, entries, err)
	}
	calls := w.Calls()
	got := s3MutationCalls(calls)
	if len(got) != 1 || got[0] != "s3:PutObject instances/i-1/boot/disk1" {
		t.Fatalf("resume should refresh boot only: %v", got)
	}
	if len(ec2RebootCalls(calls)) != 1 {
		t.Fatalf("reboots: %v", calls)
	}
}

func TestExecuteWorkflowRepairHoldOnlyBrokenRequest(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/boot/disk1", "")
	w.write("instances/i-1/boot/disk2", "")
	w.write("instances/i-1/status", statusBody(runs, "disk0", "img1", ""))
	plan := planWorkflowRepair(machine{id: "i-1", known: true, instance: instance{state: "running"}})
	if plan.Refusal != "" {
		t.Fatal(plan.Refusal)
	}
	w.Calls()
	when, err := workflowExecuteCall(t, w, plan, workflowDefinitionPrep{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if when.IsZero() {
		t.Fatal("want hold timestamp")
	}
	calls := w.Calls()
	got := s3MutationCalls(calls)
	if len(got) != 1 || got[0] != "s3:PutObject instances/i-1/hold" {
		t.Fatalf("repair must touch hold only: %v", got)
	}
	w.has("instances/i-1/boot/disk1", true)
	w.has("instances/i-1/boot/disk2", true)
	if len(ec2RebootCalls(calls)) != 1 {
		t.Fatalf("reboots: %v", calls)
	}
}

func TestExecuteWorkflowStoppedRefused(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].State = "stopped"
	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	_, a, m := operatorMachine(t, w)
	plan := workflowPlan{Request: operatorRequest{boot: 1}, ExpectedGoalDisk: 1}
	_, err := (&call{account: a, out: io.Discard}).executeWorkflowPlan(context.Background(), m, plan, workflowDefinitionPrep{})
	if err == nil || !strings.Contains(err.Error(), "start-instances") {
		t.Fatalf("execute must refuse stopped: %v", err)
	}
	for _, c := range w.Calls() {
		if strings.HasPrefix(c, "ec2:RebootInstances") || strings.HasPrefix(c, "s3:PutObject") {
			t.Fatalf("stopped must write and reboot nothing: %v", w.Calls())
		}
	}
}

func TestExecuteWorkflowDryRunRefused(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	w.write("instances/i-1/boot/disk1", "")
	w.Fail = func(call string) (int, string) {
		if call == "ec2:RebootInstances(dry run) i-1" {
			return http.StatusForbidden, "UnauthorizedOperation"
		}
		return 0, ""
	}
	ctx, a, m := operatorMachine(t, w)
	plan := planWorkflowResume(ctx, m, false, a.evaluateOperator)
	w.Calls()
	_, err := (&call{account: a, out: io.Discard}).executeWorkflowPlan(ctx, m, plan, workflowDefinitionPrep{})
	if err == nil || !strings.Contains(err.Error(), "nothing was written") {
		t.Fatalf("dry run failure: %v", err)
	}
	if calls := w.Calls(); len(calls) != 1 || calls[0] != "ec2:RebootInstances(dry run) i-1" {
		t.Fatalf("only the permission check should run: %v", calls)
	}
}

func TestExecuteWorkflowConflictNoReboot(t *testing.T) {
	w := newWorld(t)
	w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
	w.write(ownDisk1, "STAGE1_IMAGE=x\n")
	w.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
	ctx, a, m := operatorMachine(t, w)
	prep, err := a.prepareWorkflowDefinition(ctx, m, 1, "web")
	if err != nil {
		t.Fatal(err)
	}
	plan := planWorkflowSetup(ctx, m, workflowSetupInput{Yes: true}, a.evaluateOperator)
	w.Calls()
	w.write(ownDisk1, "STAGE1_IMAGE=changed\n")
	_, err = (&call{account: a, out: io.Discard, yes: true}).executeWorkflowPlan(ctx, m, plan, prep)
	if err == nil || !strings.Contains(err.Error(), "somebody else changed") {
		t.Fatalf("conflict: %v", err)
	}
	calls := w.Calls()
	if len(ec2RebootCalls(calls)) != 0 {
		t.Fatalf("must not reboot on conflict: %v", calls)
	}
}

func TestExecuteWorkflowOneRebootOnSuccess(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	w.write("instances/i-1/boot/disk0", "")
	w.write("instances/i-1/disk1/install", "")
	w.write("instances/i-1/disk1/nextboot", "")
	plan := planWorkflowRepair(machine{id: "i-1", known: true, instance: instance{state: "running", bucket: fakeaws.Bucket}})
	w.Calls()
	when, err := workflowExecuteCall(t, w, plan, workflowDefinitionPrep{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if when.IsZero() {
		t.Fatal("timestamp")
	}
	calls := w.Calls()
	if len(ec2RebootCalls(calls)) != 1 {
		t.Fatalf("want one reboot, got %v", calls)
	}
	if !strings.Contains(strings.Join(calls, "\n"), "ec2:RebootInstances(dry run) i-1") {
		t.Fatalf("want dry run before writes: %v", calls)
	}
}

func TestExecuteWorkflowConfirmReasons(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	ctx, a, m := operatorMachine(t, w)
	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 1}, a.evaluateOperator)
	if plan.Refusal == "" {
		t.Fatal("want planner refusal without yes")
	}
	plan.Refusal = ""
	_, err := workflowExecuteCall(t, w, plan, workflowDefinitionPrep{}, false)
	if err == nil || !strings.Contains(err.Error(), "confirmation needed") {
		t.Fatalf("confirm: %v", err)
	}
}

func TestExecuteWorkflowRebootFailureLeavesVerifiedRequest(t *testing.T) {
	w := newWorld(t)
	w.Fail = func(call string) (int, string) {
		if call == "ec2:RebootInstances i-1" {
			return http.StatusForbidden, "UnauthorizedOperation"
		}
		return 0, ""
	}
	ctx, a, m := operatorMachine(t, w)
	plan := planWorkflowSetup(ctx, m, workflowSetupInput{}, a.evaluateOperator)
	plan.Request.pairs = testPairs(w)
	_, err := (&call{account: a, out: io.Discard}).executeWorkflowPlan(ctx, m, plan, workflowDefinitionPrep{})
	if err == nil || !strings.Contains(err.Error(), "already in S3") || !strings.Contains(err.Error(), "instance show i-1") {
		t.Fatalf("want warning that S3 was updated: %v", err)
	}
	w.has("instances/i-1/disk1/install", true)
	w.has("instances/i-1/disk1/nextboot", true)
	w.rebooted("single failed reboot attempt", "i-1")
}
