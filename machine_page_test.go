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

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

// allowedDisks is the disks that a list of choices offers, as in "1 2".
func allowedDisks(all diskChoices) string {
	var disks []string
	for _, d := range all {
		if d.Refusal == "" {
			disks = append(disks, fmt.Sprint(d.Disk))
		}
	}
	return strings.Join(disks, " ")
}

func TestMachinePageChoices(t *testing.T) {
	now := time.Now()
	ago := func(minutes int) time.Time { return now.Add(-time.Duration(minutes) * time.Minute) }
	for _, tc := range []struct {
		name          string
		single        bool // disk 2 is not attached
		status        string
		files         map[string]time.Time
		ping          time.Time
		active        string
		progress      string
		install, boot string
	}{
		{"disk 1 runs", false, statusBody(starts, "disk1", "a", "b"), map[string]time.Time{"status": ago(20), bootDisk1: ago(21)}, now, "disk1", "", "2", "0 1 2"},
		{"disk 2 runs", false, statusBody(starts, "disk2", "a", "b"), map[string]time.Time{"status": ago(20), bootDisk2: ago(21)}, now, "disk2", "", "1", "0 1 2"},
		{"the memory OS stays under hold", false, statusBody(stays, "disk0", "a", ""), map[string]time.Time{"status": ago(20), "hold": ago(21)}, now, "disk0", "", "1 2", "0 1"},
		{"the only OS disk runs", true, statusBody(starts, "disk1", "a", ""), map[string]time.Time{"status": ago(20), bootDisk1: ago(21)}, now, "disk1", "", "1", "0 1"},
		{"only one OS disk, in memory", true, statusBody(stays, "disk0", "", ""), map[string]time.Time{"status": ago(20)}, now, "disk0", "", "1", "0"},
		{"no report", false, "", map[string]time.Time{}, now, "unknown", "", "", "0"},
		{"SSM is silent since the report", false, statusBody(starts, "disk1", "a", "b"), map[string]time.Time{"status": ago(5), bootDisk1: ago(6)}, ago(7), "unknown", "pending", "", ""},
		{"SSM is silent for an hour", false, statusBody(starts, "disk1", "a", "b"), map[string]time.Time{"status": ago(90), bootDisk1: ago(91)}, ago(60), "unknown", "", "", "0 1 2"},
		{"a new request, and no reboot", false, statusBody(starts, "disk1", "a", "b"), map[string]time.Time{"status": ago(20), "hold": ago(2)}, now, "unknown", "pending", "", ""},
		{"the reboot never came", false, statusBody(starts, "disk1", "a", "b"), map[string]time.Time{"status": ago(20), "hold": ago(12)}, now, "unknown", "timeout", "", "0 1 2"},
		{"an install runs", false, statusBody(runs, "disk0", "a", "b"),
			map[string]time.Time{"status": ago(2), bootDisk0: ago(3), "disk2/install": ago(3), "disk2/nextboot": ago(3)}, now, "unknown", "pending", "", ""},
		{"an install failed", false, statusBody(stays, "disk0", "a", ""),
			map[string]time.Time{"status": ago(1), bootDisk0: ago(3), "disk2/install": ago(3), "disk2/nextboot": ago(3)}, now, "disk0", "failed", "1 2", "0 1"},
		{"an install takes too long", false, statusBody(runs, "disk0", "a", "b"),
			map[string]time.Time{"status": ago(1), bootDisk0: ago(16), "disk1/install": ago(16), "disk1/nextboot": ago(16)}, now, "unknown", "timeout", "", "0 1 2"},
		{"waits for its first install", false, statusBody(stays, "disk0", "old", ""), map[string]time.Time{"status": ago(20), "prepare": ago(3)}, now, "disk0", "", "1 2", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := testMachineRunning(t)
			if !tc.single {
				m = withDisk2(m)
			}
			if tc.status != "" {
				m = withStatus(m, tc.status)
			}
			m.files = tc.files
			p := newMachinePage(m, tc.ping, now)
			active := "unknown"
			if p.unknown == "" {
				active = fmt.Sprintf("disk%d", p.active)
			}
			if active != tc.active || p.progress != tc.progress || allowedDisks(p.install) != tc.install || allowedDisks(p.boot) != tc.boot {
				t.Errorf("active %s (%s), progress %q (%s), install [%s], boot [%s]", active, p.unknown, p.progress, p.reason, p.install, p.boot)
			}
			if tc.name == "the only OS disk runs" && !strings.Contains(p.install[0].Warning, "running OS") {
				t.Error("no warning before the running OS is wiped")
			}
			if tc.name == "an install failed" && !strings.Contains(p.reason, "still in S3") {
				t.Errorf("the page does not say that the wipe still waits: %s", p.reason)
			}
		})
	}

	m := withStatus(testMachineRunning(t), statusBody(starts, "disk1", "a", ""))
	m.files, m.instance.state = map[string]time.Time{"status": ago(20)}, "stopped"
	if p := newMachinePage(m, now, now); p.unknown == "" || allowedDisks(p.install)+allowedDisks(p.boot) != "" {
		t.Errorf("a stopped machine: %+v", p)
	}
}

func TestMachinePageMembership(t *testing.T) {
	u := newUI(t)
	u.Instances["i-2"] = fakeaws.New("")
	u.write("instances/i-2/assigned/"+webRole, "")
	u.Instances["i-3"] = fakeaws.New("")
	u.write("instances/i-3/unassigned", "")
	u.aged("instances/i-3/hold", "standby token", 3*time.Minute)
	u.aged("instances/i-3/status", statusBody(stays, "disk0", "", ""), 2*time.Minute)
	for id, reason := range map[string]string{"i-2": "missing used/i-2", "i-3": "requires a verified role assignment"} {
		for _, action := range []string{`install",{"disk":"1","definition":"default"}`, `boot",{"disk":"1"}`} {
			name, body, _ := strings.Cut(action, `",`)
			u.refuses("/api/machines/"+id+"/"+name, body, reason)
		}
	}
}

// Boot disk 0 always writes the emergency hold, which ends the standby eligibility. The operator reads so first.
func TestMachinePageStandbyHold(t *testing.T) {
	const boot = "/api/machines/i-3/boot"
	u := newUI(t)
	u.Instances["i-3"] = fakeaws.New("")
	u.write("instances/i-3/unassigned", "")
	u.aged("instances/i-3/hold", "standby token", 3*time.Minute)
	u.aged("instances/i-3/status", statusBody(stays, "disk0", "", ""), 2*time.Minute)
	choices := strJSON(u.jsonShow("/api/instances/i-3")["BOOT_CHOICES"])
	warning, _ := u.preview(boot, `{"disk":"0"}`)["warning"].(string)
	for _, word := range []string{"takes the place of a standby hold", "assign", "aws ec2 reboot-instances --instance-ids i-3"} {
		if !strings.Contains(choices, word) || !strings.Contains(warning, word) {
			t.Errorf("no %q in the choices %s or the preview %s", word, choices, warning)
		}
	}
	if row := uiRow(t, u.jsonList("/api/standby"), "i-3"); row["READY"] != true {
		t.Fatalf("before the hold: %v", row)
	}
	u.want(u.call("POST", boot, u.approveAction(boot, `{"disk":"0"}`)), http.StatusOK)
	if row := uiRow(t, u.jsonList("/api/standby"), "i-3"); row["READY"] != false || !strings.Contains(strJSON(row["PROBLEM"]), "emergency hold") {
		t.Errorf("after the hold: %v", row)
	}
	// Nobody may reboot a machine with conflicting markers into standby. It stays held until somebody inspects it.
	u.write("instances/i-3/assigned/"+webRole, "")
	if warning := u.preview(boot, `{"disk":"0"}`)["warning"]; warning != "" {
		t.Errorf("a quarantined machine got the standby warning %v", warning)
	}
	if err := os.Remove(filepath.Join(u.Dir, "instances/i-3/assigned/"+webRole)); err != nil {
		t.Fatal(err)
	}
	// A new launch without membership loses its enrollment in the same way. A broken role catalog hides no loss, but
	// then the page does not advise a reboot either.
	if err := os.Rename(filepath.Join(u.Dir, "instances/i-3/unassigned"), filepath.Join(u.Dir, "teams/stray")); err != nil {
		t.Fatal(err)
	}
	if warning := strJSON(u.preview(boot, `{"disk":"0"}`)["warning"]); !strings.Contains(warning, "enroll") {
		t.Errorf("a new launch got the warning %q", warning)
	}
	u.write("instances/i-3/unassigned", "")
	if warning := strJSON(u.preview(boot, `{"disk":"0"}`)["warning"]); !strings.Contains(warning, "assign") || strings.Contains(warning, "aws ec2") {
		t.Errorf("a pool machine with a broken catalog got the warning %q", warning)
	}
	if err := os.Remove(filepath.Join(u.Dir, "teams/stray")); err != nil {
		t.Fatal(err)
	}
	if warning := u.preview("/api/machines/i-1/boot", `{"disk":"0"}`)["warning"]; warning != "" {
		t.Errorf("an assigned machine got the standby warning %v", warning)
	}
}

// preview is what the page shows before the confirmation.
func (u ui) preview(path, body string) map[string]any {
	u.t.Helper()
	p, _ := u.want(u.call("POST", path, body), http.StatusConflict).json()["preview"].(map[string]any)
	if p == nil {
		u.t.Fatalf("%s has no preview", path)
	}
	return p
}

// Everything that the page shows before the confirmation comes from the preview, and the confirmation holds only for it.
func TestMachinePagePreview(t *testing.T) {
	const install, boot, body = "/api/machines/i-1/install", "/api/machines/i-1/boot", `{"disk":"2","definition":"next"}`
	const status, installed = "instances/i-1/status", "instances/i-1/disk2/installed.json"
	u := newUI(t)
	u.Instances["i-1"].Volumes = append(u.Instances["i-1"].Volumes, "/dev/sdc")
	other := push(t, strings.Replace(u.two, "os:1", "other:1", 1))
	u.aged("instances/i-1/boot/disk1", "", 3*time.Minute)
	u.aged(status, statusBody(starts, "disk1", u.two, u.two), 2*time.Minute)
	u.write(definitionFile("next"), "STAGE1_IMAGE="+u.one+"\nSTAGE2_IMAGE="+u.two+"\n")
	check := func(path, body, installed, replacement string, active bool) {
		t.Helper()
		p := u.preview(path, body)
		if !strings.HasPrefix(strJSON(p["installed"]), installed) || !strings.HasPrefix(strJSON(p["replacement"]), replacement) ||
			(replacement == "") != (p["replacement"] == "") || p["active"] != active || p["instance_id"] != "i-1" {
			t.Errorf("%s %s: %v", path, body, p)
		}
	}
	check(install, body, u.two, u.two+"@sha256:", false)
	check(boot, `{"disk":"1"}`, u.two, "", false)

	// Another operator edits the definition, and another install finishes.
	approval := u.approveAction(install, body)
	u.write(definitionFile("next"), "STAGE1_IMAGE="+u.one+"\nSTAGE2_IMAGE="+other+"\n")
	check(install, body, u.two, other+"@sha256:", false)
	u.staleAction(install, approval)
	approval, bootApproval := u.approveAction(install, body), u.approveAction(boot, `{"disk":"2"}`)
	u.aged(installed, testInstall(u.one, other), 4*time.Minute)
	check(install, body, other+"@sha256:", other, false)
	u.staleAction(install, approval)
	u.staleAction(boot, bootApproval)
	// The same images from another install are another OS.
	approval = u.approveAction(boot, `{"disk":"2"}`)
	u.aged(installed, strings.Replace(testInstall(u.one, other), "11111111", "22222222", 1), 4*time.Minute)
	u.staleAction(boot, approval)
	// The machine booted again since the preview.
	approval = u.approveAction(install, body)
	u.aged(status, statusBody(starts, "disk1", u.two, u.two), time.Minute)
	u.staleAction(install, approval)

	// Disk 2 is gone, so disk 1 is the only one and may be erased while it runs.
	u.Instances["i-1"].Volumes = u.Instances["i-1"].Volumes[:2]
	check(install, `{"disk":"1","definition":"next"}`, u.two, other, true)
}

// A dialog for disk 0 that is still open says nothing about a machine that has booted another disk since.
func TestMachinePageStaleBoot0(t *testing.T) {
	const boot, body = "/api/machines/i-1/boot", `{"disk":"0"}`
	u := newUI(t)
	u.Instances["i-1"].Volumes = append(u.Instances["i-1"].Volumes, "/dev/sdc")
	u.aged("instances/i-1/boot/disk1", "", 5*time.Minute)
	u.aged("instances/i-1/status", statusBody(starts, "disk1", u.two, u.two), 4*time.Minute)
	approval := u.approveAction(boot, body)
	if err := os.Remove(filepath.Join(u.Dir, "instances/i-1/boot/disk1")); err != nil {
		t.Fatal(err)
	}
	u.aged("instances/i-1/boot/disk2", "", 3*time.Minute)
	u.aged("instances/i-1/status", statusBody(starts, "disk2", u.two, u.two), 2*time.Minute)
	u.staleAction(boot, approval)

	u.aged(holdKey, "hold one", 90*time.Second)
	u.pinMarkerTime(holdKey)
	u.aged("instances/i-1/status", statusBody(stays, "disk0", u.two, u.two), time.Minute)
	approval = u.approveAction(boot, body)
	u.write(holdKey, "hold two")
	u.pinMarkerTime(holdKey)
	u.staleAction(boot, approval)
	u.want(u.call("POST", boot, u.approveAction(boot, body)), http.StatusOK)
	u.ok("workflow repair i-1 --no-wait") // the CLI needs no preview
}

// The memory OS removes nextboot, install and boot/disk0 one after the other, and writes the new boot file last.
func TestMachinePageProgressWithoutMarkers(t *testing.T) {
	failed := statusBody(stays, "disk0", "", "b") + statusLineHandoverFailed + "\nboot/disk2 PUT failed\n"
	const boot0, installed = "boot/disk0", "disk2/installed.json"
	for _, tc := range []struct {
		name           string
		status         string
		age            time.Duration
		files          []string // in the order of their writes, 10 seconds apart, the last one 1 minute ago
		progress, goal string
		boot           string
	}{
		{"nothing left", statusBody(runs, "disk0", "a", "b"), time.Minute, nil, progressPending, "unknown", ""},
		{"nothing left for too long", statusBody(runs, "disk0", "a", "b"), 11 * time.Minute, nil, progressTimeout, "unknown", "0 1 2"},
		{"the last write failed", failed, time.Minute, nil, progressFailed, "unknown", "0 2"},
		{"the delete of boot/disk0 failed", failed, time.Second, []string{boot0}, progressFailed, "unknown", "0 2"},
		{"install is gone", statusBody(runs, "disk0", "a", "b"), time.Second, []string{boot0, installed}, progressPending, "unknown", ""},
		{"nextboot is gone", statusBody(runs, "disk0", "a", "b"), time.Second, []string{boot0, "disk2/install", installed}, progressPending, "unknown", ""},
		{"the operator asked for the memory OS", statusBody(runs, "disk0", "a", "b"), time.Second, []string{installed, boot0}, progressPending, "disk0", ""},
		{"a new request after the failure", failed, 5 * time.Minute, []string{boot0}, progressPending, "disk0", ""},
		{"at rest", statusBody(stays, "disk0", "a", "b"), time.Minute, nil, "", "", "0 1 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			m := withDisk2(withStatus(testMachineRunning(t), tc.status))
			m.files = map[string]time.Time{"status": now.Add(-tc.age)}
			for i, key := range tc.files {
				m.files[key] = now.Add(-time.Minute - time.Duration(len(tc.files)-1-i)*10*time.Second)
			}
			p := newMachinePage(m, now, now)
			got := map[string]any{}
			for _, f := range p.fields() {
				got[f.name] = f.value
			}
			if got["PROGRESS"] != tc.progress || got["PROGRESS_GOAL"] != tc.goal || allowedDisks(p.boot) != tc.boot {
				t.Errorf("progress %v (%v), goal %v, boot [%s]", got["PROGRESS"], got["PROGRESS_REASON"], got["PROGRESS_GOAL"], p.boot)
			}
		})
	}
}

func TestMachinePageInstall(t *testing.T) {
	const install, boot = "/api/machines/i-1/install", "/api/machines/i-1/boot"
	u := newUI(t)
	u.Instances["i-1"].Volumes = append(u.Instances["i-1"].Volumes, "/dev/sdc")
	u.aged("instances/i-1/boot/disk1", "", 3*time.Minute)
	u.aged("instances/i-1/status", statusBody(starts, "disk1", u.two, ""), 2*time.Minute)
	u.write(definitionFile("rocky"), "STAGE1_IMAGE="+u.one+"\nSTAGE2_IMAGE="+u.two+"\n")

	// The first request writes nothing, also when the CLI would not ask.
	u.Calls()
	approval := u.approveAction(install, `{"disk":"2","definition":"rocky"}`)
	if calls := u.Calls(); len(calls) != 0 {
		t.Fatalf("the preview did %v", calls)
	}
	u.want(u.call("POST", install, `{"disk":"2","definition":"rocky","yes":true}`), http.StatusBadRequest, "confirmation")
	u.want(u.call("POST", install, `{"disk":"2"}`), http.StatusBadRequest, "definition")
	u.want(u.call("POST", boot, `{"disk":"2","definition":"rocky"}`), http.StatusBadRequest, "definition")
	u.refuses(install, `{"disk":"1","definition":"rocky"}`, "disk 1 is the running OS")
	u.refuses(install, `{"disk":"0","definition":"rocky"}`, "not a choice")
	u.refuses(boot, `{"disk":"2"}`, "no installed OS is known on disk 2")

	// The tag moves after the preview. The operator did not agree to this image.
	push(t, u.two)
	u.staleAction(install, approval)
	approval = u.approveAction(install, `{"disk":"2","definition":"rocky"}`)

	// The other disk runs by now, so the choice is no longer allowed.
	disk1 := filepath.Join(u.Dir, "instances/i-1/boot/disk1")
	if err := os.Rename(disk1, filepath.Join(u.Dir, "instances/i-1/boot/disk2")); err != nil {
		t.Fatal(err)
	}
	u.aged("instances/i-1/status", statusBody(starts, "disk2", u.two, u.two), 2*time.Minute)
	u.refuses(install, approval, "disk 2 is the running OS")
	if err := os.Rename(filepath.Join(u.Dir, "instances/i-1/boot/disk2"), disk1); err != nil {
		t.Fatal(err)
	}
	u.aged("instances/i-1/status", statusBody(starts, "disk1", u.two, ""), 2*time.Minute)

	u.Calls()
	u.want(u.call("POST", install, u.approveAction(install, `{"disk":"2","definition":"rocky"}`)), http.StatusOK)
	u.rebooted("install", "i-1")
	u.has("instances/i-1/disk2/nextboot", true)
	if got := u.identity("instances/i-1/disk2/install"); got.Stage2Image != u.two {
		t.Errorf("the request has %+v", got)
	}

	// From now on nothing competes with the install, until it is complete or has failed.
	show := u.jsonShow("/api/instances/i-1")
	if show["PROGRESS"] != progressPending || show["PROGRESS_GOAL"] != "disk2" || show["ACTIVE"] != "unknown" {
		t.Errorf("after the confirmation: %v %v %v", show["PROGRESS"], show["PROGRESS_GOAL"], show["ACTIVE"])
	}
	u.refuses(boot, `{"disk":"0"}`, "last request is not complete")
	u.refuses(install, `{"disk":"1","definition":"rocky"}`, "last request is not complete")
	u.ok("instance hold i-1") // the emergency hold of the CLI always works
}

func TestMachinePageBoot(t *testing.T) {
	const boot = "/api/machines/i-1/boot"
	u := newUI(t)
	u.aged("instances/i-1/boot/disk1", "", 3*time.Minute)
	u.aged("instances/i-1/status", statusBody(starts, "disk1", u.two, ""), 2*time.Minute)
	u.Calls()
	approval := u.approveAction(boot, `{"disk":"0"}`)
	if calls := u.Calls(); len(calls) != 0 {
		t.Fatalf("the preview did %v", calls)
	}
	u.want(u.call("POST", boot, approval), http.StatusOK)
	u.has(holdKey, true)
	u.rebooted("boot 0", "i-1")

	u.aged(holdKey, "hold token", 3*time.Minute)
	u.aged("instances/i-1/status", statusBody(stays, "disk0", u.two, ""), 2*time.Minute)
	if show := u.jsonShow("/api/instances/i-1"); show["ACTIVE"] != "disk0" || show["PROGRESS"] != "" {
		t.Fatalf("in the memory OS: %v %v", show["ACTIVE"], show["ACTIVE_UNKNOWN"])
	}
	approval = u.approveAction(boot, `{"disk":"1"}`)

	// EC2 refuses the reboot after the request is in S3. The page keeps saying so, also after a reload.
	u.Fail = func(call string) (int, string) {
		if call == "ec2:RebootInstances i-1" {
			return http.StatusForbidden, "UnauthorizedOperation"
		}
		return 0, ""
	}
	before := u.bucket()
	u.want(u.call("POST", boot, approval), http.StatusBadGateway, "already in S3")
	u.Fail = nil
	u.has(holdKey, false)
	if maps.Equal(before, u.bucket()) {
		t.Error("the boot request is not in S3")
	}
	if show := u.jsonShow("/api/instances/i-1"); show["PROGRESS"] != progressPending || !strings.Contains(strJSON(show["PROGRESS_REASON"]), "has not reported since") {
		t.Errorf("after a refused reboot: %v %v", show["PROGRESS"], show["PROGRESS_REASON"])
	}
	u.aged("instances/i-1/boot/disk1", "", 11*time.Minute)
	u.aged("instances/i-1/status", statusBody(stays, "disk0", u.two, ""), 12*time.Minute)
	if show := u.jsonShow("/api/instances/i-1"); show["PROGRESS"] != progressTimeout {
		t.Errorf("after 11 minutes: %v %v", show["PROGRESS"], show["PROGRESS_REASON"])
	}
	u.approveAction(boot, `{"disk":"1"}`)
}

func TestMachinePageVerify(t *testing.T) {
	u := newUI(t)
	u.want(u.call("POST", "/api/machines/i-1/verify", `{}`), http.StatusOK, `"VERIFICATION": "unverified"`)
	u.want(u.call("POST", "/api/machines/x/verify", `{}`), http.StatusBadRequest, "not a valid instance id")
}
