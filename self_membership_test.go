//go:build !stage1

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

const guestAssignment = "instances/i-1/assigned/test/app/web"

func newGuestWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.write(guestAssignment, "")
	w.write("used/i-1", "")
	w.write("teams/test/app/web/role-web.id", "")
	w.write("teams/test/app/web/definition.env", "DEFINITION=default\n")
	return w
}

func TestGuestIgnoresPlacementTags(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	md := fakeaws.Metadata("i-1", "other")
	t.Setenv("AWS_EC2_METADATA_SERVICE_ENDPOINT", "http://"+serve(t, func(rw http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/tags/instance/") && !strings.HasSuffix(r.URL.Path, "/ec2-install-boot-bucket") {
			t.Errorf("unexpected placement lookup %s", r.URL.Path)
		}
		md.ServeHTTP(rw, r)
	}))
	w.write("instances/i-1/disk1/install", "")
	w.write("definitions/other/definition.env", "STAGE2_IMAGE=other\n")
	w.write("teams/test/app/web/definition.env", "DEFINITION=default\nKERNEL_OPTIONS=from-role\n")
	w.ok("self show", "INSTANCE_ID=i-1\nROLE_ID=role-web\n", "DISK1_STAGE2_IMAGE="+w.two+"\n", "DISK1_KERNEL_OPTIONS=from-role\n")
	if err := os.Remove(filepath.Join(w.Dir, guestAssignment)); err != nil {
		t.Fatal(err)
	}
	w.ok("self show", "ROLE_ID=\n", "PROBLEM=missing membership", "DISK1_INSTALL=no\n")
	if calls := w.Calls(); len(calls) != 0 {
		t.Fatalf("guest wrote %v", calls)
	}
}

func TestGuestMembershipBlocks(t *testing.T) {
	for _, tc := range []struct {
		name    string
		remove  []string
		add     []string
		problem string
	}{
		{"missing claim", []string{"used/i-1"}, nil, "used/i-1"},
		{"conflict", nil, []string{"unassigned"}, "conflicting membership"},
		{"no hold", []string{"used/i-1", guestAssignment}, []string{"unassigned"}, "requires hold"},
		{"held install", []string{"used/i-1", guestAssignment}, []string{"unassigned", "hold", "disk1/install"}, "requires hold"},
		{"held settings", []string{"used/i-1", guestAssignment}, []string{"unassigned", "hold", "disk2/definition.env"}, "requires hold"},
		{"clean standby", []string{"used/i-1", guestAssignment}, []string{"unassigned", "hold"}, "PROBLEM=\n"},
		{"invalid request", nil, []string{"boot/disk1", "disk1/install"}, "not allowed"},
		{"pending boot", nil, []string{"prepare", "boot/disk1"}, "HOLD=no\nBOOT=disk0\nPROBLEM=instances/i-1/prepare"},
		{"held pending boot", nil, []string{"hold", "prepare", "boot/disk1"}, "HOLD=yes\nBOOT=disk0\nPROBLEM=instances/i-1/prepare"},
		{"both installs", nil, []string{"prepare", "disk1/install", "disk2/install"}, "prepare"},
		{"nextboot of the other disk", nil, []string{"prepare", "disk1/install", "disk2/nextboot"}, "prepare"},
		{"boot of the other disk", nil, []string{"prepare", "boot/disk2", "disk1/installed.json"}, "prepare"},
		{"waiting", nil, []string{"prepare"}, "PROBLEM=\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGuestWorld(t)
			withInstanceRole(t)
			for _, key := range tc.remove {
				if err := os.Remove(filepath.Join(w.Dir, key)); err != nil {
					t.Fatal(err)
				}
			}
			for _, key := range tc.add {
				w.write(instanceFile("i-1", key), "")
			}
			w.Fail = func(call string) (int, string) {
				if strings.HasSuffix(call, "/definition.env") {
					t.Errorf("read settings: %s", call)
				}
				return 0, ""
			}
			w.ok("self show", tc.problem, "\nBOOT=disk0\n", "\nDISK1_INSTALL=no\n", "\nDISK2_INSTALL=no\n", "\nNEXTBOOT=\n")
			for _, token := range []string{"", "absent"} {
				t.Setenv(envSelfBootInstallComplete, token)
				w.fails("self boot disk2", "self boot")
			}
			if calls := w.Calls(); len(calls) != 0 {
				t.Fatalf("blocked guest wrote %v", calls)
			}
		})
	}
}

func TestGuestPrepareInstall(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/prepare", "")
	w.write("instances/i-1/disk2/install", "")
	w.write(ownDisk2, "DEFINITION=default\n")
	w.ok("self show", "ROLE_ID=role-web\n", "PROBLEM=\n", "DISK2_INSTALL=yes\n", "DISK2_STAGE2_IMAGE="+w.two+"\n")
	w.write("instances/i-1/prepare", "bad")
	w.ok("self show", "prepare must be empty", "DISK2_INSTALL=no\n")
}

func TestGuestDeniedClaim(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk1", "")
	w.Fail = func(call string) (int, string) {
		if call == "s3:GetObject used/i-1" {
			return 403, "AccessDenied"
		}
		return 0, ""
	}
	w.refused("self show", "AccessDenied", "used/i-1")
	w.refused("self boot disk2", "AccessDenied", "used/i-1")
	w.write("instances/i-1/hold", "")
	w.ok("self show", "ROLE_ID=\nHOLD=yes\nBOOT=disk0\n", "AccessDenied")
}

func TestGuestOwnershipChangeDuringSettingsRead(t *testing.T) {
	for _, key := range []string{"used/i-1", "teams/test/app/web/role-web.id", guestAssignment, "instances/i-1/prepare"} {
		t.Run(key, func(t *testing.T) {
			w := newGuestWorld(t)
			withInstanceRole(t)
			w.write("instances/i-1/disk1/install", "")
			w.write(ownDisk1, "DEFINITION=default\n")
			w.write("instances/i-1/prepare", "")
			w.Fail = func(call string) (int, string) {
				if call == "s3:GetObject "+defaultFile {
					if err := os.Remove(filepath.Join(w.Dir, key)); err != nil {
						t.Error(err)
					}
					switch key {
					case "teams/test/app/web/role-web.id":
						w.write("teams/test/app/web/role-new.id", "")
					case guestAssignment:
						w.write("instances/i-1/assigned/test/app/api", "")
						w.write("teams/test/app/api/role-api.id", "")
						w.write("teams/test/app/api/definition.env", "DEFINITION=default\n")
					}
				}
				return 0, ""
			}
			out := w.ok("self show", "BOOT=disk0\n", "DISK1_INSTALL=no\n", "DISK1_STAGE2_IMAGE=\n")
			if strings.Contains(out, "\nPROBLEM=\n") {
				t.Fatal(out)
			}
		})
	}
}
