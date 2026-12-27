//go:build !stage1

package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func testMachineRunning(t *testing.T) machine {
	t.Helper()
	return machine{
		id:       "i-1",
		instance: instance{state: "running", volumes: []string{"/dev/sdb"}},
		known:    true,
		files:    map[string]time.Time{},
	}
}

func withStatus(m machine, body string) machine {
	m.status = parseStatus([]byte(body))
	return m
}

func withDisk2(m machine) machine {
	m.instance.volumes = append(m.instance.volumes, "/dev/sdc")
	return m
}

func workflowTestAccount() *account {
	a := accountFromStore(fakeS3{defaultFile: "STAGE1_IMAGE=one\nSTAGE2_IMAGE=two\n"})
	a.objects[ownDisk1] = object{}
	a.objects[ownDisk2] = object{}
	return a
}

func TestPlanWorkflowSetupBrokenSecondDisk(t *testing.T) {
	a := workflowTestAccount()
	a.objects[ownDisk2] = object{data: []byte("bad line\n"), found: true}
	m := withDisk2(testMachineRunning(t))
	plan := planWorkflowSetup(context.Background(), m, workflowSetupInput{Yes: true}, a.evaluateOperator)
	if !strings.Contains(plan.Refusal, ownDisk2) || len(plan.ConfirmReasons) != 0 {
		t.Fatalf("broken settings must block setup even with --yes: %+v", plan)
	}
}

func TestPlanWorkflowSetupOneDisk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withStatus(testMachineRunning(t), statusBody(runs, "disk0", "", ""))

	plan := planWorkflowSetup(ctx, m, workflowSetupInput{}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("refused: %s", plan.Refusal)
	}
	if plan.Request.install != 1 || plan.Request.nextboot != 1 || plan.Request.boot != 0 {
		t.Fatalf("request=%+v", plan.Request)
	}
	if plan.ExpectedGoalDisk != 1 {
		t.Fatalf("goal=%d", plan.ExpectedGoalDisk)
	}
	if len(plan.Messages) == 0 || !strings.Contains(plan.Messages[0], "disk 2") {
		t.Fatalf("messages=%v", plan.Messages)
	}
}

func TestPlanWorkflowSetupTwoDisks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(starts, "disk1", "a", "b")))

	plan := planWorkflowSetup(ctx, m, workflowSetupInput{Yes: true}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("refused: %s", plan.Refusal)
	}
	if plan.Request.install != 3 {
		t.Fatalf("install mask=%d", plan.Request.install)
	}
}

func TestPlanWorkflowSetupNeedsYesForOS(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withStatus(testMachineRunning(t), statusBody(starts, "disk1", "img1", ""))

	plan := planWorkflowSetup(ctx, m, workflowSetupInput{}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "confirmation needed") {
		t.Fatalf("want confirmation refusal, got %q", plan.Refusal)
	}
	if !strings.Contains(plan.Refusal, "disk 1 has img1") {
		t.Fatalf("confirm=%v refusal=%s", plan.ConfirmReasons, plan.Refusal)
	}

	ok := planWorkflowSetup(ctx, m, workflowSetupInput{Yes: true}, workflowTestAccount().evaluateOperator)
	if ok.Refusal != "" {
		t.Fatalf("with yes: %s", ok.Refusal)
	}
}

func TestPlanWorkflowSetupReplacesHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := testMachineRunning(t)
	m.files = map[string]time.Time{"hold": time.Now(), "boot/disk1": time.Now(), bootDisk2: time.Now()}

	plan := planWorkflowSetup(ctx, m, workflowSetupInput{Yes: true}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("held+broken: %s", plan.Refusal)
	}
	if plan.Request.boot != 0 || plan.Request.install != 1 {
		t.Fatalf("request=%+v", plan.Request)
	}
}

func TestPlanWorkflowSetupStopped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := testMachineRunning(t)
	m.state = "stopped"

	plan := planWorkflowSetup(ctx, m, workflowSetupInput{Yes: true}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "start-instances") {
		t.Fatalf("want start advice, got %q", plan.Refusal)
	}
}

func TestPlanWorkflowSetupInterruptInstall(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := testMachineRunning(t)
	m.files = map[string]time.Time{"boot/disk0": time.Now(), "disk1/install": time.Now()}
	m.status = parseStatus([]byte(statusBody(runs, "disk0", "", "")))

	plan := planWorkflowSetup(ctx, m, workflowSetupInput{}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "installing") {
		t.Fatalf("want install interrupt confirm, got %q", plan.Refusal)
	}
	plan = planWorkflowSetup(ctx, m, workflowSetupInput{Yes: true}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("with yes: %s", plan.Refusal)
	}
}

func TestPlanWorkflowBootMemoryOS(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := testMachineRunning(t)
	m.files = map[string]time.Time{"hold": time.Now(), "disk1/install": time.Now()}
	m.status = parseStatus([]byte(statusBody(runs, "disk0", "", "")))

	plan := planWorkflowBoot(ctx, m, workflowBootInput{Disk: 0}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("boot 0 during install: %s", plan.Refusal)
	}
	if plan.Request.install != 0 {
		t.Fatalf("request=%+v", plan.Request)
	}
}

func TestPlanWorkflowBootInterruptInstall(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := testMachineRunning(t)
	m.files = map[string]time.Time{"boot/disk0": time.Now(), "disk1/install": time.Now()}
	m.status = parseStatus([]byte(statusBody(runs, "disk0", "old", "")))

	plan := planWorkflowBoot(ctx, m, workflowBootInput{Disk: 1}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "installing") {
		t.Fatalf("want confirm, got %q", plan.Refusal)
	}
	plan = planWorkflowBoot(ctx, m, workflowBootInput{Disk: 1, Yes: true}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("with yes: %s", plan.Refusal)
	}
}

func TestPlanWorkflowBootKnownEmpty(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withStatus(testMachineRunning(t), statusBody(runs, "disk0", "", ""))

	plan := planWorkflowBoot(ctx, m, workflowBootInput{Disk: 1}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "workflow deploy") {
		t.Fatalf("want deploy advice, got %q", plan.Refusal)
	}
}

func TestPlanWorkflowBootUnknownStatus(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := testMachineRunning(t)
	m.files = map[string]time.Time{"boot/disk0": time.Now()}

	plan := planWorkflowBoot(ctx, m, workflowBootInput{Disk: 1}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("unknown status should allow boot: %s", plan.Refusal)
	}
	found := false
	for _, w := range plan.Messages {
		if w == e4NoStatusWarn {
			found = true
		}
	}
	if !found {
		t.Fatalf("want E4 warning, messages=%v", plan.Messages)
	}
}

func TestPlanWorkflowBootDisk2Absent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withStatus(testMachineRunning(t), statusBody(starts, "disk2", "", "img2"))

	plan := planWorkflowBoot(ctx, m, workflowBootInput{Disk: 2}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "not attached") {
		t.Fatalf("want absent disk 2 refusal, got %q", plan.Refusal)
	}
}

func TestPlanWorkflowBootBothOSes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(starts, "disk2", "one", "two")))

	plan := planWorkflowBoot(ctx, m, workflowBootInput{Disk: 2}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("boot disk 2: %s", plan.Refusal)
	}
	if plan.ExpectedGoalDisk != 2 {
		t.Fatalf("goal=%d", plan.ExpectedGoalDisk)
	}
}

func TestPlanWorkflowSetupRunningOSWipe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withStatus(testMachineRunning(t), statusBody(starts, "disk1", "img1", ""))

	plan := planWorkflowSetup(ctx, m, workflowSetupInput{}, workflowTestAccount().evaluateOperator)
	if !strings.Contains(plan.Refusal, "runs now") {
		t.Fatalf("want running wipe caution, got %q", plan.Refusal)
	}
}

func TestPlanWorkflowDeployExplicitDisk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withStatus(testMachineRunning(t), statusBody(starts, "disk1", "img1", ""))

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 1}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "confirmation needed") {
		t.Fatalf("want running wipe confirm, got %q", plan.Refusal)
	}
	plan = planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 1, Yes: true}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("with yes: %s", plan.Refusal)
	}
	if plan.Request.install != 1 || plan.Request.nextboot != 1 || plan.Request.boot != 0 {
		t.Fatalf("request=%+v", plan.Request)
	}
	if plan.ExpectedGoalDisk != 1 {
		t.Fatalf("goal=%d", plan.ExpectedGoalDisk)
	}
}

func TestPlanWorkflowDeployImplicitInactive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(starts, "disk1", "one", "two")))

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("implicit inactive disk: %s", plan.Refusal)
	}
	if plan.Request.install != 2 {
		t.Fatalf("install mask=%d", plan.Request.install)
	}
	if plan.Request.nextboot != 2 {
		t.Fatalf("nextboot=%d", plan.Request.nextboot)
	}
}

func TestPlanWorkflowDeployImplicitOneDisk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withStatus(testMachineRunning(t), statusBody(runs, "disk0", "", ""))

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("one disk implicit: %s", plan.Refusal)
	}
	if plan.Request.install != 1 {
		t.Fatalf("install=%d", plan.Request.install)
	}
}

func TestPlanWorkflowDeployImplicitAmbiguous(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(runs, "disk0", "a", "b")))

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "--disk 1") || !strings.Contains(plan.Refusal, "--disk 2") {
		t.Fatalf("want both deploy commands, got %q", plan.Refusal)
	}

	m = withDisk2(testMachineRunning(t))
	plan = planWorkflowDeploy(ctx, m, workflowDeployInput{}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "--disk 1") {
		t.Fatalf("unknown status: %q", plan.Refusal)
	}
}

func TestPlanWorkflowDeployBootOtherDisk(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(starts, "disk2", "one", "two")))

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Boot: 2}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("deploy disk1 boot2: %s", plan.Refusal)
	}
	if plan.Request.install != 1 || plan.Request.nextboot != 2 || plan.ExpectedGoalDisk != 2 {
		t.Fatalf("request=%+v goal=%d", plan.Request, plan.ExpectedGoalDisk)
	}
}

func TestPlanWorkflowDeployInactiveOverwriteNoYes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(starts, "disk1", "one", "two")))

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 2}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("inactive overwrite should not need yes: %s", plan.Refusal)
	}
}

func TestPlanWorkflowDeployDisk2Absent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withStatus(testMachineRunning(t), statusBody(starts, "disk1", "img1", ""))

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 2}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "create-volume") || !strings.Contains(plan.Refusal, "/dev/sdc") {
		t.Fatalf("want attach advice, got %q", plan.Refusal)
	}
}

func TestPlanWorkflowDeployStopped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := testMachineRunning(t)
	m.state = "stopped"

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 1, Yes: true}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "start-instances") {
		t.Fatalf("want start advice, got %q", plan.Refusal)
	}
}

func TestPlanWorkflowDeployInterruptInstall(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := testMachineRunning(t)
	m.files = map[string]time.Time{"boot/disk0": time.Now(), "disk1/install": time.Now()}
	m.status = parseStatus([]byte(statusBody(runs, "disk0", "", "")))

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 1}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "installing") {
		t.Fatalf("want install interrupt confirm, got %q", plan.Refusal)
	}
	plan = planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 1, Yes: true}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("with yes: %s", plan.Refusal)
	}
}

func TestPlanWorkflowDeployBrokenDiskYesNoOverride(t *testing.T) {
	a := workflowTestAccount()
	a.objects[ownDisk1] = object{data: []byte("bad line\n"), found: true}
	m := testMachineRunning(t)

	plan := planWorkflowDeploy(context.Background(), m, workflowDeployInput{Disk: 1, Yes: true}, a.evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, ownDisk1) {
		t.Fatalf("broken settings must block deploy even with --yes: %+v", plan)
	}
}

func TestPlanWorkflowDeployReplacesHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := testMachineRunning(t)
	m.files = map[string]time.Time{"hold": time.Now(), "boot/disk1": time.Now(), bootDisk2: time.Now()}

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 1, Yes: true}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("held+broken: %s", plan.Refusal)
	}
	if plan.Request.install != 1 || plan.Request.nextboot != 1 {
		t.Fatalf("request=%+v", plan.Request)
	}
}

func TestPlanWorkflowDeployKnownEmptyBoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withStatus(testMachineRunning(t), statusBody(runs, "disk0", "", ""))

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 1, Boot: 1}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("empty disk install: %s", plan.Refusal)
	}
	m = withDisk2(m)
	plan = planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 1, Boot: 2, Yes: true}, workflowTestAccount().evaluateOperator)
	if !strings.Contains(plan.Refusal, "disk 2, which has no installed OS") || len(plan.ConfirmReasons) > 0 {
		t.Fatalf("installing disk 1 cannot make an empty disk 2 bootable: %+v", plan)
	}
}
