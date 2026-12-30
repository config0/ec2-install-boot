//go:build !stage1

package main

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

func testWorkflowDefinitionMachine() machine {
	return machine{
		id:       "i-1",
		member:   webAssignment(),
		instance: instance{bucket: fakeaws.Bucket, state: "running", volumes: []string{"/dev/sdb", "/dev/sdc"}},
		known:    true,
		files:    map[string]time.Time{},
	}
}

func workflowDefinitionStore() fakeS3 {
	return fakeS3{
		roleFile(webRole):                    "DEFINITION=web\n",
		"definitions/default/definition.env": "STAGE1_IMAGE=def1\nSTAGE2_IMAGE=def2\n",
		"definitions/web/definition.env":     "STAGE1_IMAGE=web1\nSTAGE2_IMAGE=web2\n",
		ownDisk1:                             "STAGE1_IMAGE=own1\nSTAGE2_IMAGE=own2\nTRANSITION=kexec\n",
		ownDisk2:                             "STAGE2_IMAGE=only2\n",
	}
}

func TestWorkflowDefinitionPreviewNoWrites(t *testing.T) {
	w := newWorld(t)
	w.webTemplate("STAGE1_IMAGE=web1\nSTAGE2_IMAGE=web2\n")
	w.write(ownDisk1, "STAGE1_IMAGE=x\n")
	ctx := context.Background()
	a, err := openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	m := testWorkflowDefinitionMachine()
	preview, prep, err := a.workflowDefinitionPreviewAccount(ctx, m, 1, "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(prep.writes) != 1 {
		t.Fatalf("writes=%d", len(prep.writes))
	}
	if calls := w.Calls(); len(calls) != 0 {
		t.Fatalf("preview should not write S3: %v", calls)
	}
	ans, err := preview.lookupKeys(ctx, ownDisk1, m.verifiedRole())
	if err != nil {
		t.Fatal(err)
	}
	if ans.found["STAGE1_IMAGE"].value != "web1" || ans.found["STAGE2_IMAGE"].value != "web2" {
		t.Fatalf("preview lookup: %+v", ans.found)
	}
	if len(a.objects) != 0 {
		t.Fatal("preview changed the live cache")
	}
	if got := w.bucket()[ownDisk1]; got != "STAGE1_IMAGE=x\n" {
		t.Fatalf("live bucket changed: %q", got)
	}
}

func TestWorkflowDefinitionDiscardedKeysMessages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := accountFromStore(workflowDefinitionStore())
	m := testWorkflowDefinitionMachine()
	prep, err := a.prepareWorkflowDefinition(ctx, m, 3, "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(prep.writes) != 2 {
		t.Fatalf("writes=%d", len(prep.writes))
	}
	want := []string{
		"disk 1 drops STAGE1_IMAGE, STAGE2_IMAGE, TRANSITION",
		"disk 2 drops STAGE2_IMAGE",
	}
	if strings.Join(prep.messages, "\n") != strings.Join(want, "\n") {
		t.Fatalf("messages:\n%s", strings.Join(prep.messages, "\n"))
	}
}

func TestWorkflowDefinitionDisk2Only(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := accountFromStore(workflowDefinitionStore())
	m := testWorkflowDefinitionMachine()
	prep, err := a.prepareWorkflowDefinition(ctx, m, 2, "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(prep.writes) != 1 || prep.writes[0].key != ownDisk2 {
		t.Fatalf("writes=%v", prep.writes)
	}
}

func TestWorkflowDefinitionNoName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := accountFromStore(workflowDefinitionStore())
	m := testWorkflowDefinitionMachine()
	prep, err := a.prepareWorkflowDefinition(ctx, m, 3, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(prep.writes) != 0 || len(prep.messages) != 0 {
		t.Fatalf("prep=%+v", prep)
	}
}

func TestWorkflowDefinitionUnknownName(t *testing.T) {
	ctx := context.Background()
	a := accountFromStore(workflowDefinitionStore())
	m := testWorkflowDefinitionMachine()
	_, err := a.prepareWorkflowDefinition(ctx, m, 1, "-bad")
	if err == nil || !strings.Contains(err.Error(), "not a valid definition name") {
		t.Fatalf("err=%v", err)
	}
	newWorld(t)
	a, err = openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.prepareWorkflowDefinition(ctx, m, 1, "nope")
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("err=%v", err)
	}
}

func TestWorkflowDefinitionBrokenOldFile(t *testing.T) {
	w := newWorld(t)
	w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
	w.write(ownDisk1, "broken\n")
	ctx := context.Background()
	a, err := openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	m := testWorkflowDefinitionMachine()
	prep, err := a.prepareWorkflowDefinition(ctx, m, 1, "web")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.writeWorkflowDefinition(ctx, prep); err != nil {
		t.Fatal(err)
	}
	if got := w.bucket()[ownDisk1]; got != "DEFINITION=web\n" {
		t.Fatalf("bucket: %q", got)
	}
}

func TestWorkflowDefinitionConflictPreventsOverwrite(t *testing.T) {
	w := newWorld(t)
	w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
	w.write(ownDisk1, "STAGE1_IMAGE=x\n")
	w.write(ownDisk2, "STAGE2_IMAGE=y\n")
	ctx := context.Background()
	a, err := openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	m := testWorkflowDefinitionMachine()
	prep, err := a.prepareWorkflowDefinition(ctx, m, 3, "web")
	if err != nil {
		t.Fatal(err)
	}
	w.write(ownDisk2, "STAGE2_IMAGE=changed\n")
	err = a.writeWorkflowDefinition(ctx, prep)
	if err == nil {
		t.Fatal("expected conflict")
	}
	if !strings.Contains(err.Error(), ownDisk2) || !strings.Contains(err.Error(), "somebody else changed") ||
		!strings.Contains(err.Error(), ownDisk1+" was written") || strings.Contains(err.Error(), "Nothing was written") {
		t.Fatalf("err=%v", err)
	}
	if got := w.bucket()[ownDisk1]; got != "DEFINITION=web\n" {
		t.Fatalf("disk1 should be written: %q", got)
	}
	if got := w.bucket()[ownDisk2]; got != "STAGE2_IMAGE=changed\n" {
		t.Fatalf("disk2 should be unchanged: %q", got)
	}
}

func TestWorkflowDefinitionPlanWithPreview(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := accountFromStore(workflowDefinitionStore())
	m := testMachineRunning(t)
	preview, _, err := a.workflowDefinitionPreviewAccount(ctx, m, 1, "web")
	if err != nil {
		t.Fatal(err)
	}
	req := operatorRequest{boot: 0, install: 1, nextboot: 1}
	plan := planWorkflowSetup(ctx, m, workflowSetupInput{Yes: true}, preview.evaluateOperator)
	if plan.Refusal != "" {
		t.Fatalf("refusal: %s", plan.Refusal)
	}
	if plan.Request != req {
		t.Fatalf("request=%+v", plan.Request)
	}
	preview.verdicts["web1"] = verdict{digest: "sha256:" + strings.Repeat("1", 64)}
	preview.verdicts["web2"] = verdict{digest: "sha256:" + strings.Repeat("2", 64)}
	c := &call{account: preview, out: io.Discard}
	var lines []string
	if err := c.checkSelectedInstallDisks(ctx, previewOperatorRequest(m, req), &req, func(s string) { lines = append(lines, s) }); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 0 {
		t.Fatalf("refused: %v", lines)
	}
}

func TestWorkflowDefinitionReadbackAfterBothWrites(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	a, err := openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	prep, err := a.prepareWorkflowDefinition(ctx, testWorkflowDefinitionMachine(), 3, "default")
	if err != nil {
		t.Fatal(err)
	}
	w.Fail = func(call string) (int, string) {
		if call == "s3:PutObject "+ownDisk2 {
			w.write(ownDisk1, "DEFINITION=changed\n")
		}
		return 0, ""
	}
	err = a.writeWorkflowDefinition(ctx, prep)
	if err == nil || !strings.Contains(err.Error(), ownDisk1+" was written but read back with different content") {
		t.Fatalf("missed a concurrent edit of disk 1 during the disk 2 write: %v", err)
	}
	if b := w.bucket(); b[ownDisk1] != "DEFINITION=changed\n" || b[ownDisk2] != "DEFINITION=default\n" {
		t.Fatalf("unexpected settings: %v", b)
	}
}
