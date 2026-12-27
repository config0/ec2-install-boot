//go:build !stage1

package main

import (
	"slices"
	"testing"
)

func TestSelfBootInstallCompleteGuards(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(*world)
		disk    string
		wantErr string
		check   func(*testing.T, *world)
	}{
		{
			name: "rollback race before writes",
			setup: func(w *world) {
				w.write("instances/i-1/boot/disk1", "")
			},
			disk:    "disk2",
			wantErr: "install-complete self boot",
			check: func(t *testing.T, w *world) {
				w.has("instances/i-1/boot/disk1", true)
				w.has("instances/i-1/boot/disk2", false)
				if len(w.Calls()) != 0 {
					t.Fatalf("guarded self boot must not touch S3 on conflict, got %v", w.Calls())
				}
			},
		},
		{
			name: "disk0",
			setup: func(w *world) {
				w.write("instances/i-1/boot/disk0", "")
			},
			disk: "disk2",
			check: func(t *testing.T, w *world) {
				w.has("instances/i-1/boot/disk2", true)
				w.has("instances/i-1/boot/disk0", false)
			},
		},
		{
			name: "empty boot",
			setup: func(w *world) {
			},
			disk: "disk1",
			check: func(t *testing.T, w *world) {
				w.has("instances/i-1/boot/disk1", true)
			},
		},
		{
			name: "hold",
			setup: func(w *world) {
				w.write("instances/i-1/hold", "")
				w.write("instances/i-1/boot/disk0", "")
			},
			disk:    "disk1",
			wantErr: "hold is set",
			check: func(t *testing.T, w *world) {
				w.has("instances/i-1/boot/disk0", true)
			},
		},
		{
			name: "pending install",
			setup: func(w *world) {
				w.write("instances/i-1/boot/disk0", "")
				w.write("instances/i-1/disk2/install", "")
			},
			disk:    "disk1",
			wantErr: "install is still set",
		},
		{
			name: "invalid boot",
			setup: func(w *world) {
				w.write("instances/i-1/boot/disk0", "")
				w.write("instances/i-1/boot/stale", "")
			},
			disk:    "disk1",
			wantErr: "install-complete self boot",
			check: func(t *testing.T, w *world) {
				w.has("instances/i-1/boot/stale", true)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			withInstanceRole(t)
			tc.setup(w)
			t.Setenv(envSelfBootInstallComplete, "1")
			if tc.wantErr != "" {
				w.fails("self boot "+tc.disk, tc.wantErr)
			} else {
				w.ok("self boot " + tc.disk)
			}
			if tc.check != nil {
				tc.check(t, w)
			}
		})
	}
}

func TestSelfBootPlainStillClearsOtherBootOS(t *testing.T) {
	w := newWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk1", "")
	w.write("instances/i-1/boot/disk2", "")
	w.ok("self boot disk2")
	w.has("instances/i-1/boot/disk1", false)
	w.has("instances/i-1/boot/disk2", true)
}

func TestSelfBootInstallCompleteFreshListSeesNewRollback(t *testing.T) {
	w := newWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk0", "")
	listed := 0
	w.Fail = func(call string) (int, string) {
		if call == "s3:ListBucket" {
			listed++
			w.write("instances/i-1/boot/disk1", "")
		}
		return 0, ""
	}
	t.Setenv(envSelfBootInstallComplete, "1")
	w.fails("self boot disk2", "install-complete self boot")
	if listed == 0 {
		t.Fatal("guarded self boot must list the request folder before changing boot/")
	}
	w.has("instances/i-1/boot/disk1", true)
	w.has("instances/i-1/boot/disk2", false)
}

func TestSelfBootInstallCompleteSecondListDoesNotDeleteRollback(t *testing.T) {
	w := newWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk0", "")
	listed := 0
	w.Fail = func(call string) (int, string) {
		if call == "s3:ListBucket" {
			listed++
			if listed == 2 {
				w.write("instances/i-1/boot/disk1", "")
			}
		}
		return 0, ""
	}
	t.Setenv(envSelfBootInstallComplete, "1")
	w.fails("self boot disk2", "readback")
	w.has("instances/i-1/boot/disk1", true)
	w.has("instances/i-1/boot/disk2", false)
	if slices.Contains(w.Calls(), "s3:DeleteObject instances/i-1/boot/disk1") {
		t.Fatal("guarded self boot must not delete a competing OS marker")
	}
}

func TestSelfBootInstallCompleteIdempotentTarget(t *testing.T) {
	w := newWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk2", "")
	t.Setenv(envSelfBootInstallComplete, "1")
	w.ok("self boot disk2")
	if puts := w.Calls(); len(puts) != 1 || puts[0] != "s3:PutObject instances/i-1/boot/disk2" {
		t.Fatalf("idempotent refresh calls %v", puts)
	}
}
