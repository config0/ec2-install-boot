//go:build !stage1

package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

func accountFromStore(store fakeS3) *account {
	a := &account{objects: map[string]object{}, verdicts: map[string]verdict{}}
	for k, v := range store {
		if v == "S3 IS DOWN" {
			continue
		}
		a.objects[k] = object{data: []byte(v), found: true}
	}
	return a
}

func statusBody(word, boot, disk1, disk2 string) string {
	at := time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC).Format(time.RFC3339)
	return at + " abc " + word + "\nBOOT=" + boot + "\nDISK1=" + disk1 + "\nDISK2=" + disk2 + "\n"
}

func TestEvaluateOperatorE4(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := &account{objects: map[string]object{}, verdicts: map[string]verdict{}}
	base := machine{
		id:       "i-1",
		instance: instance{group: "web"},
		known:    true,
		files: map[string]time.Time{
			"boot/disk1": time.Now(),
		},
		status: parseStatus([]byte(statusBody(starts, "disk1", "img1", ""))),
	}
	state, errs, warns, err := a.evaluateOperator(ctx, base)
	if err != nil || state != 3 || len(errs) != 0 || len(warns) != 0 {
		t.Fatalf("boot disk1 with OS: state=%d errs=%v warns=%v err=%v", state, errs, warns, err)
	}

	noOS := base
	noOS.status = parseStatus([]byte(statusBody(runs, "disk0", "", "")))
	state, errs, warns, err = a.evaluateOperator(ctx, noOS)
	if err != nil || state != 0 || len(errs) != 1 || !strings.Contains(errs[0], "disk 1") {
		t.Fatalf("boot disk1 empty status disk1: state=%d errs=%v", state, errs)
	}

	noStatus := base
	noStatus.status = status{}
	state, errs, warns, err = a.evaluateOperator(ctx, noStatus)
	if err != nil || state != 3 || len(errs) != 0 || len(warns) != 1 || warns[0] != e4NoStatusWarn {
		t.Fatalf("boot disk1 no status: state=%d errs=%v warns=%v", state, errs, warns)
	}

	a = accountFromStore(fakeS3{
		"definitions/default/definition.env": "STAGE1_IMAGE=x\nSTAGE2_IMAGE=y\n",
		"definitions/web/definition.env":     "STAGE2_IMAGE=web\n",
		"instances/i-1/disk1/definition.env": "",
	})
	nextboot := machine{
		id: "i-1", instance: instance{group: "web"}, known: false,
		files: map[string]time.Time{
			"boot/disk0":     time.Now(),
			"disk1/install":  time.Now(),
			"disk2/nextboot": time.Now(),
		},
		status: parseStatus([]byte(statusBody(runs, "disk0", "img1", ""))),
	}
	state, errs, _, err = a.evaluateOperator(ctx, nextboot)
	if err != nil || state != 0 || len(errs) != 1 || !strings.Contains(errs[0], "disk 2") {
		t.Fatalf("nextboot disk2 without OS: state=%d errs=%v", state, errs)
	}
}

func TestEvaluateOperatorE5(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	a, err := openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	const own = "instances/i-1/disk1/definition.env"
	w.write(own, "STAGE2_SCRIPTS=nope\n")
	m := machine{
		id: "i-1", instance: instance{group: "web", bucket: fakeaws.Bucket, state: "running"},
		known: true,
		files: map[string]time.Time{
			"boot/disk0":    time.Now(),
			"disk1/install": time.Now(),
		},
	}
	_, errs, _, err := a.evaluateOperator(ctx, m)
	if err != nil || len(errs) == 0 {
		t.Fatalf("missing script: err=%v errs=%v", err, errs)
	}

	w.write(own, "DEFINITION=default\n")
	m2 := m
	m2.files = map[string]time.Time{"boot/disk1": time.Now()}
	m2.status = parseStatus([]byte(statusBody(starts, "disk1", "img", "")))
	state, errs, warns, err := a.evaluateOperator(ctx, m2)
	if err != nil || state != 3 || len(errs) != 0 || len(warns) != 0 {
		t.Fatalf("boot only disk: state=%d errs=%v warns=%v err=%v", state, errs, warns, err)
	}
}

func TestEvaluateOperatorE5ReadError(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.Fail = func(call string) (int, string) {
		if strings.Contains(call, "scripts/deny") {
			return http.StatusForbidden, "AccessDenied"
		}
		return 0, ""
	}
	a, err := openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	w.write("instances/i-1/disk1/definition.env", "STAGE2_SCRIPTS=deny\n")
	w.write("scripts/deny", "#")
	m := machine{
		id: "i-1", instance: instance{group: "web", bucket: fakeaws.Bucket, state: "running"},
		known: true,
		files: map[string]time.Time{"disk1/install": time.Now()},
	}
	_, _, _, err = a.evaluateOperator(ctx, m)
	if err == nil {
		t.Fatal("want read error from script lookup")
	}
}

func TestEvaluateOperatorE6(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := &account{objects: map[string]object{}, verdicts: map[string]verdict{}}
	inst := instance{group: "web", state: "running", bucket: fakeaws.Bucket}
	m := machine{
		id: "i-1", instance: inst, known: true,
		files: map[string]time.Time{"boot/disk2": time.Now()},
	}
	_, errs, _, err := a.evaluateOperator(ctx, m)
	if err != nil || len(errs) != 1 || !strings.Contains(errs[0], "/dev/sdc") {
		t.Fatalf("disk2 boot no volume: errs=%v err=%v", errs, err)
	}

	m.files = map[string]time.Time{"disk2/definition.env": time.Now()}
	_, errs, _, err = a.evaluateOperator(ctx, m)
	if err != nil || len(errs) != 0 {
		t.Fatalf("disk2 settings only: errs=%v", errs)
	}

	inst.volumes = []string{"/dev/sdc"}
	m.instance = inst
	m.files = map[string]time.Time{"boot/disk2": time.Now()}
	state, errs, _, err := a.evaluateOperator(ctx, m)
	if err != nil || state != 4 || len(errs) != 0 {
		t.Fatalf("disk2 attached: state=%d errs=%v", state, errs)
	}
}

func TestEvaluateOperatorE7Hold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := &account{objects: map[string]object{}, verdicts: map[string]verdict{}}
	m := machine{
		id: "i-1", instance: instance{group: "web"}, known: true, hold: true,
		files: map[string]time.Time{
			"hold":       time.Now(),
			"boot/disk1": time.Now(),
			"stray":      time.Now(),
		},
		status: parseStatus([]byte(statusBody(runs, "disk0", "", ""))),
	}
	state, errs, warns, err := a.evaluateOperator(ctx, m)
	if err != nil || state != 1 || len(warns) != 1 || !strings.Contains(warns[0], "stray") {
		t.Fatalf("hold: state=%d errs=%v warns=%v", state, errs, warns)
	}
	if len(errs) != 1 || !strings.Contains(errs[0], "disk 1") {
		t.Fatalf("hold still reports E4: errs=%v", errs)
	}

	m.hold = false
	m.files = map[string]time.Time{"boot/disk1": time.Now(), "boot/disk2": time.Now()}
	state, errs, _, err = a.evaluateOperator(ctx, m)
	if err != nil || state != 0 || len(errs) == 0 {
		t.Fatalf("invalid unheld: state=%d errs=%v", state, errs)
	}
}

func TestEvaluateOperatorStaleHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := &account{objects: map[string]object{}, verdicts: map[string]verdict{}}
	staleHold := machine{
		id: "i-1", instance: instance{group: "web"}, known: true, hold: true,
		files: map[string]time.Time{
			"boot/disk1": time.Now(),
			"boot/disk2": time.Now(),
		},
		status: parseStatus([]byte(statusBody(runs, "disk0", "", ""))),
	}
	state, errs, _, err := a.evaluateOperator(ctx, staleHold)
	if err != nil || state != 0 || len(errs) == 0 {
		t.Fatalf("stale m.hold without hold file: state=%d errs=%v err=%v", state, errs, err)
	}

	staleNoHold := machine{
		id: "i-1", instance: instance{group: "web"}, known: true, hold: false,
		files: map[string]time.Time{
			"hold":       time.Now(),
			"boot/disk1": time.Now(),
		},
		status: parseStatus([]byte(statusBody(runs, "disk0", "", ""))),
	}
	state, errs, _, err = a.evaluateOperator(ctx, staleNoHold)
	if err != nil || state != 1 || len(errs) == 0 {
		t.Fatalf("hold file with stale m.hold=false: state=%d errs=%v err=%v", state, errs, err)
	}
}

func TestOperatorShowListSync(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")

	// Disk 2 in sync: status and boot/disk2 agree, nothing newer than status.
	w.aged("instances/i-1/status", statusBody(starts, "disk2", "", "img2"), 2*time.Minute)
	w.aged("instances/i-1/boot/disk2", "", 3*time.Minute)
	r := w.show("i-1")
	if r["SYNC"] != "in sync" || r["CURRENT_BOOT"] != "disk2" || r["DISK2"] != "img2" || r["REQUESTED_BOOT"] != "disk2" {
		t.Fatalf("disk2 in sync: %v", r)
	}

	// Reissuing the same request must still require a fresh status.
	w.aged("instances/i-1/boot/disk2", "", time.Minute)
	var rows []map[string]any
	w.json("instance list", &rows)
	if len(rows) != 1 || rows[0]["SYNC"] != "needs a reboot" || w.show("i-1")["SYNC"] != "needs a reboot" {
		t.Fatalf("reissued request: %v", rows)
	}

	// Changed request: status still on disk2, S3 asks for disk1.
	if err := os.Remove(filepath.Join(w.Dir, "instances/i-1/boot/disk2")); err != nil {
		t.Fatal(err)
	}
	w.write("instances/i-1/boot/disk1", "")
	r = w.show("i-1")
	if r["SYNC"] != "needs a reboot" || r["REQUESTED_BOOT"] != "disk1" || r["CURRENT_BOOT"] != "disk2" {
		t.Fatalf("changed request: %v", r)
	}

	// Hold targets disk0 while an OS runs on disk2.
	w.write("instances/i-1/hold", "")
	r = w.show("i-1")
	if r["HOLD"] != true || r["REQUESTED_BOOT"] != "disk0" || r["SYNC"] != "needs a reboot" || r["STATE"].(float64) != 1 {
		t.Fatalf("hold: %v", r)
	}

	// No status: installed images unknown, not empty.
	if err := os.Remove(filepath.Join(w.Dir, "instances/i-1/status")); err != nil {
		t.Fatal(err)
	}
	r = w.show("i-1")
	if r["DISK1"] != "unknown" || r["DISK2"] != "unknown" || r["CURRENT_BOOT"] != "unknown" || r["SYNC"] == "in sync" {
		t.Fatalf("absent status: %v", r)
	}
}

func TestMachineOfLoadsStatus(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	a, err := openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	w.write("instances/i-1/status", statusBody(starts, "disk1", "a", ""))
	entries, err := a.list(ctx, "instances/i-1/")
	if err != nil {
		t.Fatal(err)
	}
	files := folders(entries)["i-1"]
	m, err := a.machineOf(ctx, "i-1", instance{group: "web", bucket: fakeaws.Bucket}, true, files)
	if err != nil {
		t.Fatal(err)
	}
	if m.status.word != starts || m.status.disk1 != "a" {
		t.Fatalf("status %+v", m.status)
	}

	w.write("instances/i-1/status", "broken\n")
	a2, err := openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	entries, err = a2.list(ctx, "instances/i-1/")
	if err != nil {
		t.Fatal(err)
	}
	files = folders(entries)["i-1"]
	m, err = a2.machineOf(ctx, "i-1", instance{group: "web", bucket: fakeaws.Bucket}, true, files)
	if err != nil || m.status.word != "" {
		t.Fatalf("malformed: err=%v status=%+v", err, m.status)
	}
}
