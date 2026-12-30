//go:build !stage1

package main

import (
	"fmt"
	"strings"
	"testing"
)

// Start with a separate bucket so each test supplies its own membership evidence.
func fleetMembershipWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.Dir = t.TempDir()
	w.write(defaultFile, "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\n")
	w.write(definitionFile("shared"), "KERNEL_OPTIONS=shared\n")
	w.write("teams/data/db/server/role-abc.id", "")
	w.write(roleFile("data/db/server"), "DEFINITION=shared\nKERNEL_OPTIONS=server\n")
	return w
}

func TestFleetAssignedSettings(t *testing.T) {
	w := fleetMembershipWorld(t)
	w.write("instances/i-1/assigned/data/db/server", "")
	w.write("used/i-1", "")
	w.write(ownDisk2, "DEFINITION=alternate\n")
	w.write(definitionFile("alternate"), "KERNEL_OPTIONS=alternate\nSTAGE2_SCRIPTS=start.sh\n")
	w.write(scriptFile("start.sh"), "")
	r := w.show("i-1")
	for key, want := range map[string]any{
		"MEMBERSHIP": "assigned/data/db/server", "ROLE": "data/db/server", "ROLE_ID": "role-abc",
		"USED": true, "PREPARING": false, "DISK1_DEFINITION": "shared", "DISK2_DEFINITION": "alternate",
		"DISK1_KERNEL_OPTIONS": "server", "DISK1_KERNEL_OPTIONS_FROM": roleFile("data/db/server"),
		"DISK2_KERNEL_OPTIONS": "alternate", "DISK2_KERNEL_OPTIONS_FROM": definitionFile("alternate"),
	} {
		if r[key] != want {
			t.Errorf("%s = %v, want %v", key, r[key], want)
		}
	}
	ctx, a, m := operatorMachine(t, w)
	if used, err := a.machineUsesScript(ctx, m, "start.sh"); err != nil || !used {
		t.Fatalf("disk 2 script use = %v, %v", used, err)
	}
	w.ok("instance list --definition alternate --json", "i-1", "assigned/data/db/server", "role-abc")
}

func TestFleetStandby(t *testing.T) {
	w := fleetMembershipWorld(t)
	w.write("instances/i-1/unassigned/data", "")
	w.write("instances/i-1/hold", "standby token")
	w.write("instances/i-1/status", statusBody(stays, "disk0", "", ""))
	w.write("used/i-99", "")
	w.write("membership.lock", "token")
	r := w.show("i-1")
	if r["STATE"] != 1.0 || r["USED"] != false || r["DISK1_STAGE1_IMAGE"] != nil || fmt.Sprint(r["ERRORS"]) != "[]" {
		t.Fatalf("held standby: %v", r)
	}
	if out := w.ok("check"); strings.Contains(out, "WARNING") {
		t.Fatalf("unexpected warning: %s", out)
	}
	w.write("instances/i-1/disk1/install", "")
	w.write(ownDisk2, "DEFINITION=shared\n")
	w.write("instances/i-1/status", statusBody(stays, "disk0", "old", ""))
	w.refused("check", "standby must not have disk1/install", "standby must not have disk2/definition.env", "installed OS")
}

func TestFleetNoSettingsWithoutOwnership(t *testing.T) {
	for _, tc := range []struct{ marker, problem string }{
		{"", "missing membership"},
		{"unassigned", "standby requires hold"},
		{"assigned/data/db/server", "used/i-1"},
		{"assigned/data/db/unknown", "unknown, incomplete or invalid role"},
	} {
		t.Run(tc.problem, func(t *testing.T) {
			w := fleetMembershipWorld(t)
			if tc.marker != "" {
				w.write(instanceFile("i-1", tc.marker), "")
			}
			w.write(ownDisk1, "DEFINITION=shared\n")
			w.write(ownDisk2, "DEFINITION=shared\n")
			w.write("instances/i-1/disk1/install", "")
			w.Fail = func(call string) (int, string) {
				if strings.HasPrefix(call, "s3:GetObject ") && strings.HasSuffix(call, "/definition.env") {
					return 403, "AccessDenied"
				}
				return 0, ""
			}
			r := w.show("i-1")
			if !strings.Contains(fmt.Sprint(r["ERRORS"]), tc.problem) || r["DISK1_DEFINITION"] != nil || r["DISK2_DEFINITION"] != nil {
				t.Fatalf("unverified machine: %v", r)
			}
			w.ok("instance list --json", tc.problem)
			w.Fail = func(call string) (int, string) {
				if call == "s3:GetObject "+ownDisk1 || call == "s3:GetObject "+ownDisk2 {
					return 403, "AccessDenied"
				}
				return 0, ""
			}
			w.refused("check", tc.problem)
		})
	}
}

func TestFleetPrepare(t *testing.T) {
	w := fleetMembershipWorld(t)
	w.write("instances/i-1/assigned/data/db/server", "")
	w.write("used/i-1", "")
	w.write("instances/i-1/prepare", "")
	ctx, a, m := operatorMachine(t, w)
	for _, tc := range []struct {
		req   operatorRequest
		state int // 0 is refused
	}{{operatorRequest{install: 1}, 5}, {operatorRequest{install: 1, nextboot: 1}, 6}, {operatorRequest{install: 3}, 0}} {
		_, state, errs, warns, err := a.checkOperatorRequest(ctx, m, tc.req)
		if err != nil || len(warns) != 0 || state != tc.state || (len(errs) == 0) != (tc.state != 0) ||
			tc.state == 0 && !strings.Contains(fmt.Sprint(errs), "prepare") {
			t.Errorf("request %+v: state %d, errors %v, warnings %v, err %v", tc.req, state, errs, warns, err)
		}
	}
	w.write("instances/i-1/boot/disk1", "")
	const problem = "instances/i-1/prepare permits boot/disk1 only after a completed install with disk1/installed.json"
	w.refused("check", problem)
	w.write("instances/i-1/status", statusBody(stays, "disk0", w.two, ""))
	for _, state := range []float64{0, 1} {
		if state == 1 {
			w.write(holdKey, "hold original")
		}
		r := w.show("i-1")
		if r["PREPARING"] != true || r["STATE"] != state || !strings.Contains(fmt.Sprint(r["ERRORS"]), problem) || fmt.Sprint(r["WARNINGS"]) != "[]" {
			t.Errorf("boot during preparation: state %v, errors %v, warnings %v", r["STATE"], r["ERRORS"], r["WARNINGS"])
		}
		w.refused("check", problem)
	}
	w.write("instances/i-1/prepare", "unexpected")
	w.refused("check", "instances/i-1/prepare must be empty")
}

func TestFleetUnusedRoleDefinition(t *testing.T) {
	w := fleetMembershipWorld(t)
	w.write("instances/i-1/unassigned", "")
	w.write("instances/i-1/hold", "standby token")
	w.write(roleFile("data/db/server"), "DEFINITION=missing\n")
	w.refused("check", roleFile("data/db/server"), "missing")
}
