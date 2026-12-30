//go:build !stage1

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

func TestOperatorRequiresAssignment(t *testing.T) {
	for _, kind := range []string{"standby", "missing claim", "conflict"} {
		t.Run(kind, func(t *testing.T) {
			w := newGuestWorld(t)
			w.write(holdKey, "standby original")
			if kind != "conflict" {
				if err := os.Remove(filepath.Join(w.Dir, "used/i-1")); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "standby" {
				if err := os.Remove(filepath.Join(w.Dir, guestAssignment)); err != nil {
					t.Fatal(err)
				}
			}
			if kind != "missing claim" {
				w.write("instances/i-1/unassigned", "")
			}
			for _, cmd := range []string{
				"instance set i-1 --kernel-options=quiet",
				"instance install i-1 --disk 1 --yes",
				"instance boot i-1 --disk 0 --yes",
				"instance reboot i-1 --yes",
				"instance clear-hold i-1 --yes",
				"workflow setup i-1 --definition default --yes --no-wait",
				"workflow deploy i-1 --disk 1 --definition default --yes --no-wait",
				"workflow boot i-1 --disk 0 --yes --no-wait",
				"workflow resume i-1 --yes --no-wait",
			} {
				w.Calls()
				w.fails(cmd)
				if calls := w.Calls(); len(calls) != 0 {
					t.Fatalf("%s attempted writes or reboot: %v", cmd, calls)
				}
			}
			w.ok("instance hold i-1 --reboot")
			w.ok("workflow repair i-1 --no-wait")
			w.rebooted(kind, "i-1", "i-1")
		})
	}
}

func TestOperatorChecksEntireBatch(t *testing.T) {
	w := newGuestWorld(t)
	w.Instances["i-2"] = fakeaws.New("web")
	w.write("instances/i-2/unassigned", "")
	w.write("instances/i-2/hold", "standby token")
	w.refused("instance set i-1 i-2 --kernel-options=quiet", "i-2")
	w.refused("instance boot i-1 i-2 --disk 0 --reboot --yes", "i-2")
}

func TestOperatorRechecksClaim(t *testing.T) {
	for _, tc := range []struct{ command, changeAt string }{
		{"workflow setup i-1 --definition default --yes --no-wait", "ec2:RebootInstances(dry run) i-1"},
		{"instance boot i-1 --disk 0 --reboot", "s3:PutObject instances/i-1/boot/disk0"},
		{"instance set i-1 --kernel-options=quiet", "s3:PutObject " + ownDisk1},
	} {
		t.Run(tc.command, func(t *testing.T) {
			w := newGuestWorld(t)
			w.write(holdKey, "hold original")
			w.Fail = func(call string) (int, string) {
				if call == tc.changeAt {
					w.write("used/i-1", "invalid")
				}
				return 0, ""
			}
			w.fails(tc.command, "used/i-1")
			w.rebooted(tc.command)
			w.has(holdKey, true)
			if strings.HasPrefix(tc.command, "workflow") {
				w.has(ownDisk1, false)
			}
		})
	}
}

func TestOperatorPrepare(t *testing.T) {
	w := newGuestWorld(t)
	const prefix = "instances/i-1/"
	w.aged(prefix+"prepare", "", 2*time.Hour)
	w.write(holdKey, "standby original")
	w.write(prefix+"status", statusBody(stays, "disk0", "old", ""))
	for _, cmd := range []string{
		"instance clear-hold i-1 --yes",
		"instance boot i-1 --disk 1 --yes",
		"instance install i-1 --disk 1,2 --yes",
		"instance reboot i-1 --yes",
		"workflow resume i-1 --yes --no-wait",
		"workflow boot i-1 --disk 1 --yes --no-wait",
	} {
		w.refused(cmd, "prepare")
	}
	w.ok("instance set i-1 --kernel-options=quiet")
	w.ok("instance install i-1 --disk 1 --yes")
	w.has(holdKey, false)
	w.has(prefix+"prepare", true)
	w.refused("instance boot i-1 --disk 1 --yes", "prepare")
	w.ok("instance boot i-1 --disk 0")
	w.has(prefix+"prepare", true)
	w.has(prefix+"disk1/install", false)
	w.ok("instance install i-1 --disk 1 --reboot --yes")
	if err := os.Remove(filepath.Join(w.Dir, prefix+"disk1/install")); err != nil {
		t.Fatal(err)
	}
	// A report can repeat an image from before the assignment. Only the record of the install counts.
	w.write(prefix+"status", statusBody(stays, "disk0", w.two, ""))
	w.refused("instance boot i-1 --disk 1", "prepare")
	w.write(prefix+"disk1/installed.json", testInstall(w.one, w.two))
	w.Fail = func(call string) (int, string) {
		if call == "s3:DeleteObject "+prefix+"prepare" {
			return http.StatusForbidden, "AccessDenied"
		}
		return 0, ""
	}
	w.refused("instance boot i-1 --disk 1 --reboot", "AccessDenied")
	w.Fail = nil
	w.ok("instance boot i-1 --disk 1")
	w.has(prefix+"prepare", false)
	w.has("used/i-1", true)
	w.has(guestAssignment, true)
	got := s3MutationCalls(w.Calls())
	if len(got) < 2 || got[0] != "s3:DeleteObject "+prefix+"prepare" || got[1] != "s3:PutObject "+prefix+bootDisk1 {
		t.Fatalf("prepare must be cleared before OS selection: %v", got)
	}
}

func TestOperatorPrepareInstallsAndBootsOneDisk(t *testing.T) {
	for _, disk := range []string{"1", "2"} {
		w := newGuestWorld(t)
		w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
		w.write("instances/i-1/prepare", "")
		w.write(holdKey, "standby original")
		w.write("instances/i-1/status", statusBody(stays, "disk0", "", ""))
		w.ok("workflow deploy i-1 --disk " + disk + " --definition default --yes --no-wait")
		w.has("instances/i-1/disk"+disk+"/nextboot", true)
		w.has("instances/i-1/prepare", true)
		w.has(holdKey, false)

		// The memory OS ends the install as the scripts do, then selects the disk.
		target := "disk" + disk
		prefix := "instances/i-1/" + target
		selfW := &world{Server: w.Server, t: t, one: w.one, two: w.two}
		t.Run("memory OS "+target, func(t *testing.T) {
			withInstanceRole(t)
			record := filepath.Join(t.TempDir(), "installation.json")
			body := selfW.ok("self installation " + target + " " + selfW.identity(prefix+"/install").ID)
			if err := os.WriteFile(record, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			_, at, _ := strings.Cut(strings.TrimSpace(selfW.ok("self show")), "REQUEST_AT=")
			selfW.ok("self delete " + prefix + "/nextboot")
			selfW.ok("self delete " + prefix + "/install")
			t.Setenv(envSelfBootInstallComplete, at)
			selfW.fails("self boot "+target, "prepare permits only")
			selfW.ok("self installed " + target + " " + record)
			selfW.ok("self boot " + target)
			t.Setenv(envSelfBootInstallComplete, "")
			selfW.ok("self show", "PROBLEM=\n", "BOOT="+target+"\n")
		})
		w.has("instances/i-1/prepare", true) // the machine has no right to remove it
		w.write("instances/i-1/status", statusBody(starts, target, w.two, w.two))
		w.ok("instance show i-1", "PREPARING=no\n")
		// The CLI can install the other disk and keep booting the first one.
		other := map[string]string{"1": "2", "2": "1"}[disk]
		w.ok("workflow deploy i-1 --disk " + other + " --boot " + disk + " --definition default --yes --no-wait")
		w.has("instances/i-1/disk"+other+"/install", true)
		w.has(prefix+"/nextboot", true)
		w.has("instances/i-1/prepare", false)
	}
}

func TestOperatorForgetRetainsClaim(t *testing.T) {
	w := newGuestWorld(t)
	w.Instances["i-1"].State = "terminated"
	w.refused("instance forget i-1 i-99", "EC2 must confirm")
	w.ok("instance forget i-1")
	w.has(guestAssignment, false)
	w.has("used/i-1", true)
	calls := s3MutationCalls(w.Calls())
	if !slices.Equal(calls, []string{"s3:PutObject membership.lock", "s3:DeleteObject " + guestAssignment, "s3:DeleteObject membership.lock"}) {
		t.Fatalf("retirement writes: %v", calls)
	}
}

func TestOperatorMembershipAPI(t *testing.T) {
	u := newUI(t)
	u.write("instances/i-1/assigned/bad", "")
	u.refuses("/api/instances/install", `{"ids":["i-1"],"disk":"1","yes":true}`, "assigned/bad")
	u.refuses("/api/workflows/i-1/setup", `{"definition":"default","yes":true}`, "assigned/bad")
	u.refuses("/api/instances/clear-hold", `{"ids":["i-1"],"yes":true}`, "assigned/bad")
	u.want(u.call("PUT", "/api/instances", `{"ids":["i-1"],"keys":{"KERNEL_OPTIONS":"quiet"}}`), http.StatusConflict, "assigned/bad")
	u.has(ownDisk1, false)
}

func TestOperatorRecoveryWithDeniedClaim(t *testing.T) {
	w := newGuestWorld(t)
	w.Fail = func(call string) (int, string) {
		if call == "s3:GetObject used/i-1" {
			return http.StatusForbidden, "AccessDenied"
		}
		return 0, ""
	}
	w.refused("instance install i-1 --disk 1 --yes", "AccessDenied")
	w.ok("instance hold i-1 --reboot")
	w.ok("workflow repair i-1 --no-wait")
	w.rebooted("recovery", "i-1", "i-1")
}
