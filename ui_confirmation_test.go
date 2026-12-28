//go:build !stage1

package main

import (
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (u ui) approveAction(path, body string) string {
	u.t.Helper()
	before := u.bucket()
	r := u.want(u.call("POST", path, body), http.StatusConflict, `"need_yes":true`)
	token, _ := r.json()["confirmation"].(string)
	if token == "" || !maps.Equal(before, u.bucket()) {
		u.t.Fatalf("expected a read only preview with confirmation, got %s", r.body)
	}
	fields := strings.TrimSuffix(body, "}")
	if fields != "{" {
		fields += ","
	}
	return fields + fmt.Sprintf(`"yes":true,"confirmation":%q}`, token)
}

func (u ui) staleAction(path, approval string) {
	u.t.Helper()
	before := u.bucket()
	u.Calls()
	u.want(u.call("POST", path, approval), http.StatusPreconditionFailed, "changed")
	if !maps.Equal(before, u.bucket()) {
		u.t.Error("stale approval changed the bucket")
	}
	for _, call := range u.Calls() {
		if strings.HasPrefix(call, "ec2:Reboot") || strings.HasPrefix(call, "s3:Put") || strings.HasPrefix(call, "s3:Delete") {
			u.t.Fatalf("stale approval reached %s", call)
		}
	}
}

// Model two versions in the same S3 second. Only the ETag distinguishes them.
func (u ui) pinMarkerTime(key string) {
	u.t.Helper()
	at := time.Unix(1700000000, 0)
	if err := os.Chtimes(filepath.Join(u.Dir, key), at, at); err != nil {
		u.t.Fatal(err)
	}
}

func TestUIRefreshedHoldSurvivesConfirmation(t *testing.T) {
	for _, test := range []struct{ path, body string }{
		{"/api/instances/clear-hold", `{"ids":["i-1"],"reboot":true}`},
		{"/api/workflows/i-1/resume", `{}`},
	} {
		t.Run(test.path, func(t *testing.T) {
			u := newUI(t)
			u.ok("instance install i-1 --disk 1 --yes")
			u.ok("instance hold i-1")
			u.pinMarkerTime("instances/i-1/hold")
			approval := u.approveAction(test.path, test.body)
			u.ok("instance hold i-1")
			u.pinMarkerTime("instances/i-1/hold")
			u.staleAction(test.path, approval)
		})
	}
}

func TestUIConfirmationChecksWholeBatch(t *testing.T) {
	u := newUI(t)
	u.addAssigned("i-2")
	u.ok("instance install i-1 i-2 --disk 1 --yes")
	u.ok("instance hold i-1 i-2")
	const path = "/api/instances/clear-hold"
	const body = `{"ids":["i-1","i-2"],"reboot":true}`
	approval := u.approveAction(path, body)
	u.staleAction("/api/instances/reboot", approval)
	u.staleAction(path, strings.Replace(approval, `,"i-2"`, "", 1))
	u.ok("instance hold i-2")
	u.staleAction(path, approval)
	u.want(u.call("POST", path, u.approveAction(path, body)), http.StatusOK)
	u.has("instances/i-1/hold", false)
	u.has("instances/i-2/hold", false)
}

func TestUIResumeConfirmationChecksPendingRequest(t *testing.T) {
	u := newUI(t)
	u.ok("instance install i-1 --disk 1 --yes")
	u.ok("instance hold i-1")
	const path = "/api/workflows/i-1/resume"
	u.pinMarkerTime("instances/i-1/boot/disk0")
	approval := u.approveAction(path, "{}")
	u.write("instances/i-1/boot/disk0", "replacement")
	u.pinMarkerTime("instances/i-1/boot/disk0")
	u.staleAction(path, approval)
	approval = u.approveAction(path, "{}")
	u.write("instances/i-1/disk1/nextboot", "")
	u.staleAction(path, approval)
	u.workflowNoWait("resume", u.approveAction(path, "{}"))
}

func TestUIConfirmationAfterCautionDisappears(t *testing.T) {
	u := newUI(t)
	u.ok("instance install i-1 --disk 1 --yes")
	u.ok("instance hold i-1")
	const clear = "/api/instances/clear-hold"
	const resume = "/api/workflows/i-1/resume"
	instance := u.approveAction(clear, `{"ids":["i-1"]}`)
	workflow := u.approveAction(resume, "{}")
	if err := os.Remove(filepath.Join(u.Dir, "instances/i-1/disk1/install")); err != nil {
		t.Fatal(err)
	}
	u.staleAction(clear, instance)
	u.staleAction(resume, workflow)
}

func TestUIInstallConfirmationChecksTarget(t *testing.T) {
	u := newUI(t)
	u.ok("instance hold i-1")
	const path = "/api/instances/install"
	approval := u.approveAction(path, `{"ids":["i-1"],"disk":"1","reboot":true}`)
	u.staleAction(path, strings.Replace(approval, `"reboot":true`, `"boot":"1","reboot":true`, 1))
	u.ok("instance hold i-1")
	u.staleAction(path, approval)
}

func TestUIConfirmationChecksInheritedInstallImage(t *testing.T) {
	for _, test := range []struct{ path, body string }{
		{"/api/workflows/i-1/resume", "{}"},
		{"/api/instances/clear-hold", `{"ids":["i-1"],"reboot":true}`},
		{"/api/instances/reboot", `{"ids":["i-1"]}`},
	} {
		t.Run(test.path, func(t *testing.T) {
			u := newUI(t)
			u.webTemplate("STAGE2_IMAGE=" + u.two + "\n")
			u.ok("instance install i-1 --disk 1 --yes")
			if test.path != "/api/instances/reboot" {
				u.ok("instance hold i-1")
			}
			approval := u.approveAction(test.path, test.body)
			u.write(definitionFile("web"), "STAGE2_IMAGE="+push(t, u.two+"b")+"\n")
			u.staleAction(test.path, approval)
		})
	}
}

func TestUIConfirmationChecksSecondInstallDisk(t *testing.T) {
	u := newUI(t)
	u.Instances["i-1"].Volumes = append(u.Instances["i-1"].Volumes, "/dev/sdc")
	u.ok("instance hold i-1")
	const path = "/api/instances/install"
	approval := u.approveAction(path, `{"ids":["i-1"],"disk":"1,2","reboot":true}`)
	u.write(ownDisk2, "KERNEL_OPTIONS=quiet\n")
	u.staleAction(path, approval)
}

func TestUIConfirmationUsesWorkflowDefinition(t *testing.T) {
	for _, test := range []struct{ action, body string }{
		{"setup", `{"definition":"next"}`},
		{"deploy", `{"disk":"1","definition":"next"}`},
	} {
		t.Run(test.action, func(t *testing.T) {
			u := newUI(t)
			u.ok("instance hold i-1")
			u.write(ownDisk1, "TRANSITION=switchroot\n")
			u.write(definitionFile("next"), "TRANSITION=kexec\n")
			path := u.workflowPOST(test.action, test.body)
			approval := u.approveAction(path, test.body)
			u.write(definitionFile("next"), "TRANSITION=switchroot\n")
			u.staleAction(path, approval)
			u.workflowNoWait(test.action, u.approveAction(path, test.body))
		})
	}
}
