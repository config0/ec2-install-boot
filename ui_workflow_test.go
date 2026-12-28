//go:build !stage1

package main

import (
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

func (u ui) workflowPOST(action, body string) string {
	u.t.Helper()
	return "/api/workflows/i-1/" + action
}

// workflowNoWait checks a workflow POST through the API: success, one reboot, a watch hint, no SSM.
func (u ui) workflowNoWait(action, body string, want ...string) {
	u.t.Helper()
	u.Calls()
	u.Fail = func(call string) (int, string) {
		if strings.HasPrefix(call, "ssm:") {
			u.t.Errorf("workflow %s must not call SSM: %s", action, call)
			return 403, "AccessDenied"
		}
		return 0, ""
	}
	path := u.workflowPOST(action, body)
	r := u.want(u.call("POST", path, body), http.StatusOK, want...)
	if !strings.Contains(r.body, "workflow watch i-1") {
		u.t.Errorf("%s: no follow hint: %s", path, r.body)
	}
	reboots := 0
	for _, call := range u.Calls() {
		if strings.HasPrefix(call, "ec2:RebootInstances ") {
			if call != "ec2:RebootInstances i-1" {
				u.t.Fatalf("unexpected reboot: %s", call)
			}
			reboots++
		}
	}
	if reboots != 1 {
		u.t.Fatalf("%s rebooted %d times", path, reboots)
	}
}

func (u ui) workflowAdviceReadOnly(id string, want ...string) {
	u.t.Helper()
	before := u.bucket()
	u.Calls()
	u.want(u.call("GET", "/api/workflows/"+id, ""), http.StatusOK, want...)
	if !maps.Equal(before, u.bucket()) {
		u.t.Error("advice changed the bucket")
	}
	for _, call := range u.Calls() {
		if strings.HasPrefix(call, "ec2:Reboot") || strings.HasPrefix(call, "s3:Put") || strings.HasPrefix(call, "s3:Delete") {
			u.t.Fatalf("advice wrote or rebooted: %s", call)
		}
	}
}

func (u ui) workflowWatchReadOnly(wantCode int) {
	u.t.Helper()
	before := u.bucket()
	u.Calls()
	r := u.want(u.call("GET", "/api/workflows/i-1/watch", ""), http.StatusOK)
	if got, _ := r.json()["code"].(float64); int(got) != wantCode {
		u.t.Errorf("watch code %v, want %d: %s", r.json()["code"], wantCode, r.body)
	}
	if !maps.Equal(before, u.bucket()) {
		u.t.Error("watch changed the bucket")
	}
	for _, call := range u.Calls() {
		if strings.HasPrefix(call, "ec2:Reboot") || strings.HasPrefix(call, "s3:Put") || strings.HasPrefix(call, "s3:Delete") {
			u.t.Fatalf("watch wrote or rebooted: %s", call)
		}
	}
}

func TestUIWorkflowAdviceReadOnly(t *testing.T) {
	u := newUI(t)
	u.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	u.workflowAdviceReadOnly("i-1", "img1", "workflow boot i-1 --disk 1")

	u.Instances["i-1"].State = "stopped"
	u.workflowAdviceReadOnly("i-1", "start-instances")

	u.Instances["i-1"].State = "running"
	u.write("instances/i-1/hold", "")
	u.write("instances/i-1/status", statusBody(stays, "disk0", "old", "new"))
	u.workflowAdviceReadOnly("i-1", "hold is set", "workflow resume i-1")

	u.want(u.call("GET", "/api/workflows/x", ""), http.StatusBadRequest, "not a valid instance id")
}

func TestUIWorkflowAdviceStandby(t *testing.T) {
	u := newUI(t)
	u.Instances["i-2"] = fakeaws.New("")
	u.Instances["i-2"].Tags[poolTag] = "unassigned"
	u.ok("standby enroll i-2 --yes")
	u.workflowAdviceReadOnly("i-2", "status is missing", "through EC2", "standby list")
	report := statusBody(stays, "disk0", "", "")
	u.aged("instances/i-2/status", report, time.Minute)
	u.workflowAdviceReadOnly("i-2", "newer than the standby hold", "through EC2", "standby list")
	u.aged("instances/i-2/status", report, -time.Second)
	u.workflowAdviceReadOnly("i-2", "standby is ready", "standby list")
}

func TestUIWorkflowAdviceFirstInstall(t *testing.T) {
	u := newUI(t)
	u.write("instances/i-1/prepare", "")
	u.write(holdKey, "standby original")
	u.aged("instances/i-1/status", statusBody(stays, "disk0", "", ""), time.Minute)
	u.ok("instance install i-1 --disk 1 --yes")
	u.workflowAdviceReadOnly("i-1", "instance show i-1", "instance reboot i-1", "only if", "has not rebooted")
	u.aged("instances/i-1/status", statusBody(stays, "disk0", "", ""), -time.Second)
	u.workflowAdviceReadOnly("i-1", "first install failed", "STATUS_LOG", "instance show i-1", "before retrying")
}

func TestUIWorkflowWatchCodes(t *testing.T) {
	reqAgo := 30 * time.Minute
	u := newUI(t)

	u.aged("instances/i-1/boot/disk1", "", reqAgo)
	u.aged("instances/i-1/status", statusBody(starts, "disk1", "img1", ""), 10*time.Minute)
	u.Instances["i-1"].Ping = time.Now()
	u.workflowWatchReadOnly(0)

	u.aged("instances/i-1/boot/disk1", "", reqAgo)
	u.aged("instances/i-1/status", statusBody(stays, "disk0", "img1", ""), 10*time.Minute)
	u.Instances["i-1"].Ping = time.Now()
	u.workflowWatchReadOnly(1)

	u.aged("instances/i-1/boot/disk1", "", 2*time.Minute)
	u.Instances["i-1"].Ping = time.Now()
	u.workflowWatchReadOnly(3)

	u.write("instances/i-1/boot/disk1", "")
	u.Fail = func(call string) (int, string) {
		if call == "s3:ListBucket" {
			return 403, "AccessDenied"
		}
		return 0, ""
	}
	u.workflowWatchReadOnly(2)
}

func TestUIWorkflowActionsNoWait(t *testing.T) {
	t.Run("setup", func(t *testing.T) {
		u := newUI(t)
		u.webTemplate("STAGE1_IMAGE=" + u.one + "\nSTAGE2_IMAGE=" + u.two + "\n")
		u.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
		u.workflowNoWait("setup", `{"yes":true}`, "disk 2 is not attached")
		u.has("instances/i-1/disk1/install", true)
		u.has("instances/i-1/boot/disk0", true)
	})

	t.Run("boot", func(t *testing.T) {
		u := newUI(t)
		u.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
		u.write("instances/i-1/disk1/install", "")
		u.workflowNoWait("boot", `{"disk":"0"}`, "boot/disk0")
		u.has("instances/i-1/disk1/install", false)
	})

	t.Run("deploy per disk definition", func(t *testing.T) {
		u := newUI(t)
		u.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
		u.webTemplate("STAGE1_IMAGE=" + u.one + "\nSTAGE2_IMAGE=" + u.two + "\n")
		u.Instances["i-1"].Volumes = append(u.Instances["i-1"].Volumes, "/dev/sdc")
		u.write("instances/i-1/status", statusBody(starts, "disk1", "running", ""))
		u.workflowNoWait("deploy", `{"definition":"web","boot":"1"}`, "disk 2")
		u.has("instances/i-1/disk2/install", true)
		u.has("instances/i-1/disk1/install", false)
		u.has("instances/i-1/disk1/nextboot", true)
		if got := u.bucket()[ownDisk2]; got != "DEFINITION=web\n" {
			t.Fatalf("disk 2 settings: %q", got)
		}
	})

	t.Run("repair", func(t *testing.T) {
		u := newUI(t)
		u.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
		u.workflowNoWait("repair", "{}", "hold")
		u.has("instances/i-1/hold", true)
	})

	t.Run("resume", func(t *testing.T) {
		u := newUI(t)
		u.write("instances/i-1/hold", "")
		u.write("instances/i-1/status", statusBody(stays, "disk0", "img1", ""))
		u.write("instances/i-1/boot/disk1", "")
		u.workflowNoWait("resume", "{}")
		u.has("instances/i-1/hold", false)
	})
}

func TestUIWorkflowDestructiveYesAndRefusals(t *testing.T) {
	u := newUI(t)
	u.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	u.webTemplate("STAGE1_IMAGE=" + u.one + "\nSTAGE2_IMAGE=" + u.two + "\n")
	u.write(ownDisk1, "DEFINITION=web\n")

	path := u.workflowPOST("deploy", "")
	u.needsYes(path, `{"disk":"1"}`, "wipes", "--no-wait --yes")
	u.workflowNoWait("deploy", `{"disk":"1","yes":true}`, "disk 1")

	u.Instances["i-1"].Volumes = append(u.Instances["i-1"].Volumes, "/dev/sdc")
	u.write("instances/i-1/status", statusBody(stays, "disk0", u.two, ""))
	u.write("instances/i-1/disk2/install", "")
	u.write("instances/i-1/disk1/nextboot", "")
	u.write("instances/i-1/boot/disk0", "")
	resumePath := u.workflowPOST("resume", "")
	u.needsYes(resumePath, `{}`, "confirmation needed", "--no-wait --yes")
	u.workflowNoWait("resume", `{"yes":true}`)

	u.Instances["i-1"].Volumes = u.Instances["i-1"].Volumes[:1]
	u.write("instances/i-1/status", statusBody(runs, "disk0", "a", "b"))
	u.webTemplate("STAGE1_IMAGE=" + u.one + "\nSTAGE2_IMAGE=" + u.two + "\n")
	u.Instances["i-1"].Volumes = append(u.Instances["i-1"].Volumes, "/dev/sdc")
	u.refuses(path, `{"yes":true}`, "pick a disk")

	u.Instances["i-1"].Volumes = u.Instances["i-1"].Volumes[:1]
	u.write(ownDisk2, "DEFINITION=default\n")
	u.write("instances/i-1/status", statusBody(stays, "disk0", "img1", "old"))
	u.refuses(u.workflowPOST("deploy", ""), `{"disk":"2","yes":true}`, "not attached")

	u.write("definitions/next/definition.env", "STAGE2_IMAGE="+u.two+"missing\n")
	u.refuses(path, `{"definition":"next","disk":"1","yes":true}`, u.two+"missing")
}

func TestUIWorkflowBadRequests(t *testing.T) {
	u := newUI(t)
	u.want(u.call("POST", u.workflowPOST("setup", ""), `{`), http.StatusBadRequest, "bad JSON")
	u.want(u.call("POST", u.workflowPOST("setup", ""), `{"yes":true,"extra":true}`), http.StatusBadRequest, "bad JSON")
	u.want(u.call("POST", "/api/workflows/i-1/dance", `{}`), http.StatusBadRequest, "unknown action")
	u.want(u.call("POST", u.workflowPOST("boot", ""), `{}`), http.StatusBadRequest, "workflow boot needs --disk")
	u.want(u.call("POST", u.workflowPOST("repair", ""), `{"yes":true}`), http.StatusBadRequest, "yes is not allowed")
	u.want(u.call("POST", u.workflowPOST("boot", ""), `{"disk":"1","definition":"web"}`), http.StatusBadRequest, "definition is only for setup and deploy")
	u.want(u.call("POST", u.workflowPOST("repair", ""), `{"boot":"1"}`), http.StatusBadRequest, "boot is only for deploy")
	u.want(u.call("POST", u.workflowPOST("setup", ""), `{"disk":"1"}`), http.StatusBadRequest, "disk is only for boot and deploy")
	u.want(u.call("POST", u.workflowPOST("repair", ""), `{"disk":"1"}`), http.StatusBadRequest, "disk is only for boot and deploy")
	u.want(u.call("POST", u.workflowPOST("setup", ""), `{"definition":"a/b"}`), http.StatusBadRequest, "not a valid definition name")
	u.badRequestNoSideEffects("POST", u.workflowPOST("deploy", ""), `{"disk":"","definition":"web"}`, "disk cannot be empty")
	u.badRequestNoSideEffects("POST", u.workflowPOST("deploy", ""), `{"disk":null,"definition":"web"}`, "disk cannot be null")
	u.badRequestNoSideEffects("POST", u.workflowPOST("setup", ""), `{"definition":""}`, "definition cannot be empty")
	u.badRequestNoSideEffects("POST", u.workflowPOST("deploy", ""), `{"boot":null,"disk":"1"}`, "boot cannot be null")
}

func TestUIWorkflowDeployRejectsEmptyDiskBeforeWrite(t *testing.T) {
	u := newUI(t)
	u.webTemplate("STAGE1_IMAGE=" + u.one + "\nSTAGE2_IMAGE=" + u.two + "\n")
	u.Instances["i-1"].Volumes = append(u.Instances["i-1"].Volumes, "/dev/sdc")
	u.write("instances/i-1/status", statusBody(starts, "disk1", "running", ""))
	path := u.workflowPOST("deploy", "")
	u.badRequestNoSideEffects("POST", path, `{"disk":"","definition":"web","yes":true}`, "disk cannot be empty")
	u.badRequestNoSideEffects("POST", path, `{"disk":null,"yes":true}`, "disk cannot be null")
	u.has("instances/i-1/disk2/install", false)
	u.workflowNoWait("deploy", `{"definition":"web","boot":"1","yes":true}`, "disk 2")
	u.has("instances/i-1/disk2/install", true)
}
