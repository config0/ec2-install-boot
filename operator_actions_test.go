//go:build !stage1

package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

func TestUIActionPermissions(t *testing.T) {
	u := newUI(t)
	u.Instances["i-2"] = fakeaws.New("")
	u.write("instances/i-2/assigned/"+webRole, "")
	u.Instances["i-3"] = fakeaws.New("")
	u.write("instances/i-3/unassigned", "")
	u.write("instances/i-3/hold", "standby token")
	u.write("instances/i-3/status", statusBody(stays, "disk0", "", ""))
	u.write(ownDisk1, "STAGE1_IMAGE=invalid image\n")
	u.write("instances/i-1/status", statusBody(stays, "disk0", u.two, ""))

	rows := u.jsonList("/api/instances")
	for id, reason := range map[string]string{"i-2": "missing used/i-2", "i-3": "requires a verified role assignment"} {
		for _, row := range []map[string]any{uiRow(t, rows, id), u.jsonShow("/api/instances/" + id)} {
			actions, _ := row["ALLOWED_ACTIONS"].([]any)
			if !slices.Equal(actions, []any{"hold", "repair"}) || !strings.Contains(strJSON(row["ACTION_LIMIT"]), reason) {
				t.Errorf("expected recovery only for %s: %v", id, row)
			}
		}
	}
	for _, row := range []map[string]any{uiRow(t, rows, "i-1"), u.jsonShow("/api/instances/i-1")} {
		actions, _ := row["ALLOWED_ACTIONS"].([]any)
		if len(row["ERRORS"].([]any)) == 0 || !slices.Contains(actions, any("boot")) || !slices.Contains(actions, any("set")) || row["ACTION_LIMIT"] != "" {
			t.Errorf("invalid install image should allow boot and settings: %v", row)
		}
	}
}

func TestUIPreparationActions(t *testing.T) {
	u := newUI(t)
	u.aged("instances/i-1/prepare", "", 2*time.Hour)
	u.aged("instances/i-1/boot/disk0", "", time.Hour)
	u.write("instances/i-1/disk1/install", "")
	show := u.jsonShow("/api/instances/i-1")
	if strJSON(show["ALLOWED_ACTIONS"]) != "[hold repair set install boot reboot]" || strJSON(show["BOOT_TARGETS"]) != "[0]" {
		t.Fatalf("pending first install: %v", show)
	}
	u.ok("instance boot i-1 --disk 0")
	u.aged("instances/i-1/boot/disk0", "", time.Hour)
	u.write("instances/i-1/status", statusBody(stays, "disk0", u.two, ""))
	show = u.jsonShow("/api/instances/i-1")
	if strJSON(show["ALLOWED_ACTIONS"]) != "[hold repair set install boot]" || strJSON(show["BOOT_TARGETS"]) != "[0 1]" {
		t.Fatalf("verified first install: %v", show)
	}
	u.write("instances/i-1/prepare", "broken")
	show = u.jsonShow("/api/instances/i-1")
	if strJSON(show["ALLOWED_ACTIONS"]) != "[hold repair]" || !strings.Contains(strJSON(show["ACTION_LIMIT"]), "instances/i-1/prepare") {
		t.Fatalf("invalid preparation marker: %v", show)
	}
}
