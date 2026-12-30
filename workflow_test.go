//go:build !stage1

package main

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"
)

func testMachineRunning(t *testing.T) machine {
	t.Helper()
	return machine{
		id:       "i-1",
		member:   webAssignment(),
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
	a := accountFromStore(fakeS3{roleFile(webRole): "DEFINITION=default\n", defaultFile: "STAGE1_IMAGE=one\nSTAGE2_IMAGE=two\n"})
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

func TestPlanWorkflowRepairHeldInstall(t *testing.T) {
	t.Parallel()
	m := testMachineRunning(t)
	m.files = map[string]time.Time{
		"hold":           time.Now(),
		"boot/disk0":     time.Now(),
		"disk1/install":  time.Now(),
		"disk1/nextboot": time.Now(),
	}
	before := maps.Clone(m.files)
	plan := planWorkflowRepair(m)
	if plan.Refusal != "" || !plan.Repair || plan.ExpectedGoalDisk != 0 {
		t.Fatalf("repair during held install: %+v", plan)
	}
	if plan.Request != (operatorRequest{}) || !maps.Equal(m.files, before) {
		t.Fatalf("repair must only write hold, got %+v", plan)
	}
	if len(plan.ConfirmReasons) != 0 {
		t.Fatalf("repair must not confirm: %+v", plan)
	}
}

func TestPlanWorkflowRepairBrokenRequest(t *testing.T) {
	t.Parallel()
	m := testMachineRunning(t)
	m.files = map[string]time.Time{"hold": time.Now(), "boot/disk1": time.Now(), bootDisk2: time.Now()}

	plan := planWorkflowRepair(m)
	if plan.Refusal != "" || !plan.Repair {
		t.Fatalf("repair must not refuse broken bucket: %+v", plan)
	}
}

func TestPlanWorkflowRepairStopped(t *testing.T) {
	t.Parallel()
	m := testMachineRunning(t)
	m.state = "stopped"
	plan := planWorkflowRepair(m)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "start-instances") {
		t.Fatalf("want start advice, got %q", plan.Refusal)
	}
}

func TestPlanWorkflowResumeBootDisk1(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withStatus(testMachineRunning(t), statusBody(starts, "disk1", "img1", ""))
	m.files = map[string]time.Time{"boot/disk1": time.Now()}

	plan := planWorkflowResume(ctx, m, false, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" || plan.ExpectedGoalDisk != 1 {
		t.Fatalf("resume boot disk1: %+v", plan)
	}
	if plan.Request.boot != 1 || plan.Request.install != 0 {
		t.Fatalf("request=%+v", plan.Request)
	}
}

func TestPlanWorkflowResumeClearsHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(starts, "disk2", "a", "b")))
	m.files = map[string]time.Time{"hold": time.Now(), "boot/disk2": time.Now()}

	plan := planWorkflowResume(ctx, m, false, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" || plan.ExpectedGoalDisk != 2 {
		t.Fatalf("held resume: %+v", plan)
	}
	if _, ok := m.files["hold"]; !ok {
		t.Fatal("resume planning must not mutate input files")
	}
}

func TestPlanWorkflowResumeEmptyBoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withStatus(testMachineRunning(t), statusBody(runs, "disk0", "", ""))
	m.files = map[string]time.Time{"disk1/install": time.Now()}

	plan := planWorkflowResume(ctx, m, true, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" || plan.Request.boot != 0 || plan.ExpectedGoalDisk != 0 {
		t.Fatalf("empty boot is disk0: %+v", plan)
	}
}

func TestPlanWorkflowResumePendingInstallNeedsYes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := testMachineRunning(t)
	m.files = map[string]time.Time{"hold": time.Now(), "boot/disk0": time.Now(), "disk1/install": time.Now()}

	plan := planWorkflowResume(ctx, m, false, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "confirmation needed") {
		t.Fatalf("held install resume needs yes: %+v", plan)
	}
	plan = planWorkflowResume(ctx, m, true, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" || plan.ExpectedGoalDisk != 0 {
		t.Fatalf("with yes: %+v", plan)
	}
}

func TestPlanWorkflowResumeBothInstallPartialRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(runs, "disk0", "a", "")))
	m.files = map[string]time.Time{
		"boot/disk0":     time.Now(),
		"disk1/install":  time.Now(),
		"disk2/install":  time.Now(),
		"disk2/nextboot": time.Now(),
	}

	plan := planWorkflowResume(ctx, m, true, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("dual install resume: %s", plan.Refusal)
	}
	if plan.Request.install != 3 || plan.Request.nextboot != 2 || plan.ExpectedGoalDisk != 2 {
		t.Fatalf("request=%+v goal=%d", plan.Request, plan.ExpectedGoalDisk)
	}
	// Disk 1 finished. Retrying disk 2 must not wipe disk 1 a second time.
	delete(m.files, "disk1/install")
	plan = planWorkflowResume(ctx, m, true, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" || plan.Request != (operatorRequest{install: 2, nextboot: 2, keep: true}) {
		t.Fatalf("partial retry: %+v", plan)
	}
	delete(m.files, "disk2/install")
	m.files["disk1/install"] = time.Now()
	plan = planWorkflowResume(ctx, m, true, workflowTestAccount().evaluateOperator)
	if !strings.Contains(plan.Refusal, "disk 2, which has no installed OS") {
		t.Fatalf("cannot boot an empty disk 2 after installing only disk 1: %+v", plan)
	}
}

func TestPlanWorkflowResumeKnownEmptyBootRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withStatus(testMachineRunning(t), statusBody(runs, "disk0", "", ""))
	m.files = map[string]time.Time{"boot/disk1": time.Now()}

	plan := planWorkflowResume(ctx, m, true, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "no installed OS") {
		t.Fatalf("known empty boot must refuse even with yes: %+v", plan)
	}
}

func TestPlanWorkflowResumeDisk2Absent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withStatus(testMachineRunning(t), statusBody(starts, "disk1", "img1", ""))
	m.files = map[string]time.Time{"boot/disk2": time.Now()}

	plan := planWorkflowResume(ctx, m, true, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "/dev/sdc") {
		t.Fatalf("absent disk2: %+v", plan)
	}
}

func TestPlanWorkflowResumeInvalidE2(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withStatus(testMachineRunning(t), statusBody(starts, "disk1", "img1", ""))
	m.files = map[string]time.Time{"boot/disk1": time.Now(), "disk1/install": time.Now()}

	plan := planWorkflowResume(ctx, m, true, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "not allowed while") {
		t.Fatalf("E2 must refuse: %+v", plan)
	}
}

func TestPlanWorkflowResumeInvalidBothNextboot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := testMachineRunning(t)
	m.files = map[string]time.Time{
		"boot/disk0":     time.Now(),
		"disk1/install":  time.Now(),
		"disk1/nextboot": time.Now(),
		"disk2/nextboot": time.Now(),
	}

	plan := planWorkflowResume(ctx, m, true, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "not allowed together") {
		t.Fatalf("E3 must refuse: %+v", plan)
	}
}

func TestPlanWorkflowResumeUnknownStatusWarning(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := testMachineRunning(t)
	m.files = map[string]time.Time{"boot/disk1": time.Now()}

	plan := planWorkflowResume(ctx, m, false, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("unknown status may resume with warning: %s", plan.Refusal)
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

func TestPlanWorkflowResumeBrokenDiskYesNoOverride(t *testing.T) {
	a := workflowTestAccount()
	a.objects[ownDisk1] = object{data: []byte("bad line\n"), found: true}
	m := testMachineRunning(t)
	m.files = map[string]time.Time{"boot/disk0": time.Now(), "disk1/install": time.Now()}

	plan := planWorkflowResume(context.Background(), m, true, a.evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, ownDisk1) {
		t.Fatalf("broken settings must block resume even with --yes: %+v", plan)
	}
}

func TestPlanWorkflowResumeInputImmutable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := testMachineRunning(t)
	m.files["hold"] = time.Now()
	m.files["boot/disk0"] = time.Now()
	m.files["disk1/install"] = time.Now()
	before := maps.Clone(m.files)
	_ = planWorkflowResume(ctx, m, false, workflowTestAccount().evaluateOperator)
	if !maps.Equal(before, m.files) {
		t.Fatalf("files changed: before %v after %v", before, m.files)
	}
}

func machineStatusBootMismatch(t *testing.T, statusBoot, requestedBoot string) machine {
	t.Helper()
	statusAt := mustUTC(2026, 1, 2, 10, 0)
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(starts, statusBoot, "one", "two")))
	m.files["status"] = statusAt
	m.files[requestedBoot] = statusAt.Add(time.Hour)
	return m
}

func TestOperatorRunningOSStaleBootMismatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		statusBoot, reqBoot string
	}{
		{"disk1", bootDisk2},
		{"disk2", bootDisk1},
		{"disk1", bootDisk0},
	} {
		m := machineStatusBootMismatch(t, tc.statusBoot, tc.reqBoot)
		run := operatorRunningOS(m)
		if run.Certain {
			t.Fatalf("%s vs %s: want ambiguous run, got %+v", tc.statusBoot, tc.reqBoot, run)
		}
	}
}

func TestPlanWorkflowDeployImplicitStaleStatusRefusedEvenWithYes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := machineStatusBootMismatch(t, "disk1", bootDisk2)

	for _, yes := range []bool{false, true} {
		plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Yes: yes}, workflowTestAccount().evaluateOperator)
		if plan.Refusal == "" || !strings.Contains(plan.Refusal, "--disk 1") || !strings.Contains(plan.Refusal, "--disk 2") {
			t.Fatalf("yes=%v: want implicit refusal, got %q", yes, plan.Refusal)
		}
		if strings.Contains(plan.Refusal, "confirmation needed") {
			t.Fatalf("yes=%v: ambiguous implicit must not be a yes prompt: %q", yes, plan.Refusal)
		}
	}
}

func TestPlanWorkflowDeployExplicitStaleStatusNeedsYes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := machineStatusBootMismatch(t, "disk1", bootDisk2)

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 2}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "confirmation needed") {
		t.Fatalf("want wipe confirm, got %q", plan.Refusal)
	}
	plan = planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 2, Yes: true}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("with yes: %s", plan.Refusal)
	}
}

func TestOperatorRunningOSEvidence(t *testing.T) {
	t.Parallel()
	statusAt := mustUTC(2026, 1, 2, 10, 0)
	for _, tc := range []struct {
		name     string
		m        func() machine
		wantCert bool
		wantDisk int
	}{
		{
			name: "empty initial provisioning",
			m: func() machine {
				return testMachineRunning(t)
			},
			wantCert: true,
			wantDisk: 0,
		},
		{
			name: "missing status with boot disk0",
			m: func() machine {
				m := testMachineRunning(t)
				m.files = map[string]time.Time{bootDisk0: time.Now()}
				return m
			},
			wantCert: false,
		},
		{
			name: "newer hold sole control marker",
			m: func() machine {
				m := withStatus(testMachineRunning(t), statusBody(starts, "disk1", "a", ""))
				m.files = map[string]time.Time{"status": statusAt, "hold": statusAt.Add(time.Hour)}
				return m
			},
			wantCert: false,
		},
		{
			name: "malformed listed status alone",
			m: func() machine {
				m := testMachineRunning(t)
				m.status = parseStatus([]byte("not-a-valid-status\n"))
				m.files = map[string]time.Time{"status": time.Now()}
				return m
			},
			wantCert: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := operatorRunningOS(tc.m())
			if run.Certain != tc.wantCert || run.Disk != tc.wantDisk {
				t.Fatalf("want Certain=%v Disk=%d, got %+v", tc.wantCert, tc.wantDisk, run)
			}
		})
	}
}

func TestOperatorRunningOSHoldIsNotMemoryOS(t *testing.T) {
	t.Parallel()
	m := withStatus(testMachineRunning(t), statusBody(starts, "disk1", "img1", ""))
	m.files = map[string]time.Time{"hold": time.Now(), bootDisk0: time.Now()}
	run := operatorRunningOS(m)
	if !run.Certain || run.Disk != 1 {
		t.Fatalf("hold must not override status: got %+v", run)
	}
}

func TestPlanWorkflowDeployHoldWhileOS1RunsNeedsYes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m := withStatus(testMachineRunning(t), statusBody(starts, "disk1", "img1", ""))
	m.files = map[string]time.Time{"hold": time.Now(), bootDisk0: time.Now()}

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 1}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "confirmation needed") || !strings.Contains(plan.Refusal, "runs now") {
		t.Fatalf("deploy disk 1 while OS 1 runs under hold must confirm: %q", plan.Refusal)
	}
}

func TestPlanWorkflowDeployConflictingBootUnderHoldNeedsYes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	statusAt := mustUTC(2026, 1, 2, 10, 0)
	staleBoot := statusAt.Add(time.Hour)
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(starts, "disk1", "a", "b")))
	m.files = map[string]time.Time{
		"status": statusAt, "hold": staleBoot, bootDisk1: staleBoot, bootDisk2: staleBoot,
	}

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 2}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "confirmation needed") || !strings.Contains(plan.Refusal, "may run now") {
		t.Fatalf("stale conflicting boot markers must confirm: %q", plan.Refusal)
	}
}

func TestOperatorRunningOSRunsDisk0NewerBootOrHoldAmbiguous(t *testing.T) {
	t.Parallel()
	statusAt := mustUTC(2026, 1, 2, 10, 0)
	newer := statusAt.Add(time.Hour)
	for _, key := range []string{bootDisk0, "hold"} {
		m := withDisk2(withStatus(testMachineRunning(t), statusBody(runs, "disk0", "a", "b")))
		m.files = map[string]time.Time{"status": statusAt, key: newer}
		run := operatorRunningOS(m)
		if run.Certain {
			t.Fatalf("%s newer than status: want ambiguous, got %+v", key, run)
		}
	}
}

func TestPlanWorkflowDeployRunsDisk0NewerBootDisk0ExplicitNeedsYes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	statusAt := mustUTC(2026, 1, 2, 10, 0)
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(runs, "disk0", "a", "b")))
	m.files = map[string]time.Time{"status": statusAt, bootDisk0: statusAt.Add(time.Hour)}

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 2}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "confirmation needed") {
		t.Fatalf("stale runs with queued disk0 must confirm inactive disk deploy: %q", plan.Refusal)
	}
	plan = planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 2, Yes: true}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("with yes: %s", plan.Refusal)
	}
}

func TestOperatorRunningOSStaysDisk0OlderConflictingBootMarkers(t *testing.T) {
	t.Parallel()
	statusAt := mustUTC(2026, 1, 2, 10, 0)
	staleBoot := statusAt.Add(-time.Hour)
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(stays, "disk0", "a", "b")))
	m.files = map[string]time.Time{"status": statusAt, bootDisk1: staleBoot, bootDisk2: staleBoot}

	run := operatorRunningOS(m)
	if !run.Certain || run.Disk != 0 {
		t.Fatalf("newer status wins over older boot markers: %+v", run)
	}
}

func TestPlanWorkflowDeployExplicitInactiveStaysDisk0OlderConflictingBoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	statusAt := mustUTC(2026, 1, 2, 10, 0)
	staleBoot := statusAt.Add(-time.Hour)
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(stays, "disk0", "a", "b")))
	m.files = map[string]time.Time{"status": statusAt, bootDisk1: staleBoot, bootDisk2: staleBoot}

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 2}, workflowTestAccount().evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("deploy inactive OS with confirmed memory OS must not confirm: %q", plan.Refusal)
	}
}

func TestOperatorRunningOSNewerMatchingBootStarts(t *testing.T) {
	t.Parallel()
	statusAt := mustUTC(2026, 1, 2, 10, 0)
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(starts, "disk1", "a", "b")))
	m.files = map[string]time.Time{"status": statusAt, bootDisk1: statusAt.Add(time.Hour)}

	run := operatorRunningOS(m)
	if run.Certain {
		t.Fatalf("newer boot marker matching status must be ambiguous: %+v", run)
	}
}

func TestPlanWorkflowDeployImplicitNewerMatchingBootRefusedEvenWithYes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	statusAt := mustUTC(2026, 1, 2, 10, 0)
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(starts, "disk1", "a", "b")))
	m.files = map[string]time.Time{"status": statusAt, bootDisk1: statusAt.Add(time.Hour)}

	for _, yes := range []bool{false, true} {
		plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Yes: yes}, workflowTestAccount().evaluateOperator)
		if plan.Refusal == "" || !strings.Contains(plan.Refusal, "--disk 1") || !strings.Contains(plan.Refusal, "--disk 2") {
			t.Fatalf("yes=%v: want implicit refusal, got %q", yes, plan.Refusal)
		}
	}
}

func TestOperatorRunningOSSameSecondBootDisagreement(t *testing.T) {
	t.Parallel()
	statusAt := mustUTC(2026, 1, 2, 10, 0)
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(starts, "disk1", "a", "b")))
	m.files = map[string]time.Time{"status": statusAt, bootDisk2: statusAt}

	run := operatorRunningOS(m)
	if run.Certain {
		t.Fatalf("same-second boot marker disagreement must be ambiguous: %+v", run)
	}
}

func TestPlanWorkflowDeploySameSecondBootDisagreementNeedsYes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	statusAt := mustUTC(2026, 1, 2, 10, 0)
	m := withDisk2(withStatus(testMachineRunning(t), statusBody(starts, "disk1", "a", "b")))
	m.files = map[string]time.Time{"status": statusAt, bootDisk2: statusAt}

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 2}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "confirmation needed") {
		t.Fatalf("same-second disagreement must confirm deploy: %q", plan.Refusal)
	}
}

func TestPlanWorkflowDeployNoStatusBootDisk2ExplicitDisk1NeedsYes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts := mustUTC(2026, 1, 2, 10, 0)
	m := withDisk2(testMachineRunning(t))
	m.files = map[string]time.Time{bootDisk2: ts}

	plan := planWorkflowDeploy(ctx, m, workflowDeployInput{Disk: 1}, workflowTestAccount().evaluateOperator)
	if plan.Refusal == "" || !strings.Contains(plan.Refusal, "confirmation needed") || !strings.Contains(plan.Refusal, "may run now") {
		t.Fatalf("boot disk2 without status must confirm disk 1 deploy: %q", plan.Refusal)
	}
}
