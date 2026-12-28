//go:build !stage1

package main

import (
	"os"
	"slices"
	"testing"
	"time"
)

func guardedInstallCompleteEnv(t *testing.T) string {
	t.Helper()
	self, err := openThisInstance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	entries, err := self.listRequestEntries(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return bootDisk0RequestAt("i-1", entries)
}

func TestSelfBootGuardsAndPlain(t *testing.T) {
	type finalKey struct {
		path string
		want bool
	}
	tests := []struct {
		name        string
		guarded     bool
		setup       []string
		disk        string
		wantErr     string
		wantFinal   []finalKey
		wantNoTouch bool
	}{
		{
			name:    "guarded rollback race before writes",
			guarded: true,
			setup:   []string{"instances/i-1/boot/disk1"},
			disk:    "disk2",
			wantErr: "install-complete self boot",
			wantFinal: []finalKey{
				{"instances/i-1/boot/disk1", true},
				{"instances/i-1/boot/disk2", false},
			},
			wantNoTouch: true,
		},
		{
			name:    "guarded clears disk0",
			guarded: true,
			setup:   []string{"instances/i-1/boot/disk0"},
			disk:    "disk2",
			wantFinal: []finalKey{
				{"instances/i-1/boot/disk2", true},
				{"instances/i-1/boot/disk0", false},
			},
		},
		{
			name:    "guarded empty boot",
			guarded: true,
			setup:   nil,
			disk:    "disk1",
			wantFinal: []finalKey{
				{"instances/i-1/boot/disk1", true},
			},
		},
		{
			name:    "guarded hold",
			guarded: true,
			setup:   []string{"instances/i-1/hold", "instances/i-1/boot/disk0"},
			disk:    "disk1",
			wantErr: "hold is set",
			wantFinal: []finalKey{
				{"instances/i-1/boot/disk0", true},
			},
		},
		{
			name:    "guarded pending install",
			guarded: true,
			setup:   []string{"instances/i-1/boot/disk0", "instances/i-1/disk2/install"},
			disk:    "disk1",
			wantErr: "install is still set",
		},
		{
			name:    "guarded invalid boot",
			guarded: true,
			setup:   []string{"instances/i-1/boot/disk0", "instances/i-1/boot/stale"},
			disk:    "disk1",
			wantErr: "install-complete self boot",
			wantFinal: []finalKey{
				{"instances/i-1/boot/stale", true},
			},
		},
		{
			name:  "plain clears other boot os",
			setup: []string{"instances/i-1/boot/disk1"},
			disk:  "disk2",
			wantFinal: []finalKey{
				{"instances/i-1/boot/disk1", false},
				{"instances/i-1/boot/disk2", true},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newGuestWorld(t)
			withInstanceRole(t)
			for _, k := range tc.setup {
				w.write(k, "")
			}
			if tc.guarded {
				t.Setenv(envSelfBootInstallComplete, guardedInstallCompleteEnv(t))
			}
			w.Calls()
			if tc.wantErr != "" {
				w.fails("self boot "+tc.disk, tc.wantErr)
			} else {
				w.ok("self boot " + tc.disk)
			}
			if tc.wantNoTouch && len(w.Calls()) != 0 {
				t.Fatalf("must not touch S3 on conflict, got %v", w.Calls())
			}
			for _, fk := range tc.wantFinal {
				w.has(fk.path, fk.want)
			}
		})
	}
}

func TestSelfBootInstallCompleteFreshListSeesNewRollback(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk0", "")
	t.Setenv(envSelfBootInstallComplete, guardedInstallCompleteEnv(t))
	listed := 0
	w.Fail = func(call string) (int, string) {
		if call == "s3:ListBucket" {
			listed++
			w.write("instances/i-1/boot/disk1", "")
		}
		return 0, ""
	}
	w.fails("self boot disk2", "install-complete self boot")
	if listed == 0 {
		t.Fatal("guarded self boot must list the request folder before changing boot/")
	}
	w.has("instances/i-1/boot/disk1", true)
	w.has("instances/i-1/boot/disk2", false)
}

func TestSelfBootInstallCompleteReadbackRace(t *testing.T) {
	tests := []struct {
		name       string
		inject     string
		mustDelete string
	}{
		{name: "other os marker", inject: "instances/i-1/boot/disk1", mustDelete: "instances/i-1/boot/disk1"},
		{name: "boot disk0 cancel", inject: "instances/i-1/boot/disk0", mustDelete: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := newGuestWorld(t)
			withInstanceRole(t)
			w.write("instances/i-1/boot/disk0", "")
			t.Setenv(envSelfBootInstallComplete, guardedInstallCompleteEnv(t))
			listed := 0
			w.Fail = func(call string) (int, string) {
				if call == "s3:ListBucket" {
					listed++
					if listed == 3 {
						w.write(tc.inject, "")
					}
				}
				return 0, ""
			}
			w.fails("self boot disk2", "readback")
			w.has("instances/i-1/boot/disk2", false)
			if tc.mustDelete != "" && slices.Contains(w.Calls(), "s3:DeleteObject "+tc.mustDelete) {
				t.Fatalf("must not delete %s", tc.mustDelete)
			}
			if listed < 3 {
				t.Fatalf("expected readback list, listed %d", listed)
			}
		})
	}
}

func TestSelfBootInstallCompleteRequestAtMismatch(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk0", "")
	t.Setenv(envSelfBootInstallComplete, "1")
	w.fails("self boot disk2", "request identity")
	if len(w.Calls()) != 0 {
		t.Fatalf("must not touch S3 on request identity mismatch, got %v", w.Calls())
	}
}

func TestSelfBootInstallCompleteStaleRequestAt(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	w.aged("instances/i-1/boot/disk0", "first-id", time.Hour)
	saved := guardedInstallCompleteEnv(t)
	time.Sleep(10 * time.Millisecond)
	w.write("instances/i-1/boot/disk0", "second-id")
	t.Setenv(envSelfBootInstallComplete, saved)
	w.fails("self boot disk2", "request identity")
	if len(w.Calls()) != 0 {
		t.Fatalf("must not touch S3 when boot/disk0 was replaced, got %v", w.Calls())
	}
}

func TestSelfBootInstallCompleteStaleRequestAtSameTimestamp(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	const key = "instances/i-1/boot/disk0"
	w.write(key, "first-id")
	path := w.Dir + "/" + key
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	saved := guardedInstallCompleteEnv(t)
	if err := os.WriteFile(path, []byte("second-id"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envSelfBootInstallComplete, saved)
	w.fails("self boot disk2", "request identity")
	if len(w.Calls()) != 0 {
		t.Fatalf("must not touch S3 when boot/disk0 id changed at the same time, got %v", w.Calls())
	}
	w.has(key, true)
}

func TestSelfBootInstallCompleteDisk0DeleteRace(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	const key = "instances/i-1/boot/disk0"
	w.write(key, "first-id")
	t.Setenv(envSelfBootInstallComplete, guardedInstallCompleteEnv(t))
	w.Fail = func(call string) (int, string) {
		if call == "s3:DeleteObject "+key {
			w.write(key, "replaced-during-delete")
		}
		return 0, ""
	}
	w.fails("self boot disk2", "changed during delete")
	if slices.Contains(w.Calls(), "s3:PutObject instances/i-1/boot/disk2") {
		t.Fatalf("must not write boot target on delete race, got %v", w.Calls())
	}
	w.has(key, true)
	if w.bucket()[key] != "replaced-during-delete" {
		t.Fatalf("replacement must stay, got %q", w.bucket()[key])
	}
}

func TestSelfBootInstallCompleteIdempotentTarget(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk2", "")
	t.Setenv(envSelfBootInstallComplete, guardedInstallCompleteEnv(t))
	w.ok("self boot disk2")
	if puts := w.Calls(); len(puts) != 1 || puts[0] != "s3:PutObject instances/i-1/boot/disk2" {
		t.Fatalf("idempotent refresh calls %v", puts)
	}
}
