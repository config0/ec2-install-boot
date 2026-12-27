//go:build !stage1

package main

import (
	"testing"
)

func TestSelfBootInstallCompleteGuardsRollbackRace(t *testing.T) {
	w := newWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk1", "")
	w.Calls()
	t.Setenv(envSelfBootInstallComplete, "1")
	w.fails("self boot disk2", "install-complete self boot")
	calls := w.Calls()
	if len(calls) != 0 {
		t.Fatalf("guarded self boot must not touch S3 on conflict, got %v", calls)
	}
	w.has("instances/i-1/boot/disk1", true)
	w.has("instances/i-1/boot/disk2", false)
}

func TestSelfBootInstallCompleteAllowsDisk0(t *testing.T) {
	w := newWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk0", "")
	t.Setenv(envSelfBootInstallComplete, "1")
	w.ok("self boot disk2")
	w.has("instances/i-1/boot/disk2", true)
	w.has("instances/i-1/boot/disk0", false)
}

func TestSelfBootInstallCompleteAllowsEmptyBoot(t *testing.T) {
	w := newWorld(t)
	withInstanceRole(t)
	t.Setenv(envSelfBootInstallComplete, "1")
	w.ok("self boot disk1")
	w.has("instances/i-1/boot/disk1", true)
}

func TestSelfBootInstallCompleteRejectsHold(t *testing.T) {
	w := newWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/hold", "")
	w.write("instances/i-1/boot/disk0", "")
	t.Setenv(envSelfBootInstallComplete, "1")
	w.fails("self boot disk1", "hold is set")
	w.has("instances/i-1/boot/disk0", true)
}

func TestSelfBootInstallCompleteRejectsPendingInstall(t *testing.T) {
	w := newWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk0", "")
	w.write("instances/i-1/disk2/install", "")
	t.Setenv(envSelfBootInstallComplete, "1")
	w.fails("self boot disk1", "install is still set")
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

func TestSelfBootInstallCompleteRejectsInvalidBoot(t *testing.T) {
	w := newWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk0", "")
	w.write("instances/i-1/boot/stale", "")
	t.Setenv(envSelfBootInstallComplete, "1")
	w.fails("self boot disk1", "install-complete self boot")
	if !w.hasKey("instances/i-1/boot/stale") {
		t.Fatal("guarded path must not delete invalid boot files before refusing")
	}
}

func (w *world) hasKey(key string) bool {
	w.t.Helper()
	_, ok := w.bucket()[key]
	return ok
}
