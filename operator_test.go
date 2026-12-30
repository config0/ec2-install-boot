//go:build !stage1

package main

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

func TestBucketDeleteIfMatch(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	a, err := openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	const key = "instances/i-1/boot/stale"
	w.write(key, "first-body")
	entries, err := a.bucket.list(ctx, "instances/i-1/boot/")
	if err != nil {
		t.Fatal(err)
	}
	var listedEtag string
	for _, e := range entries {
		if e.key == key {
			listedEtag = e.etag
			break
		}
	}
	if listedEtag == "" || listedEtag[0] != '"' {
		t.Fatalf("list etag %q", listedEtag)
	}
	w.write(key, "replaced-body")
	err = a.bucket.deleteIfMatch(ctx, key, listedEtag)
	var changed changedError
	if !errors.As(err, &changed) || string(changed) != key {
		t.Fatalf("stale etag delete: err=%v", err)
	}
	if w.bucket()[key] != "replaced-body" {
		t.Fatal("mismatch delete removed the object")
	}
	entries, err = a.bucket.list(ctx, "instances/i-1/boot/")
	if err != nil {
		t.Fatal(err)
	}
	var currentEtag string
	for _, e := range entries {
		if e.key == key {
			currentEtag = e.etag
			break
		}
	}
	if currentEtag == listedEtag {
		t.Fatal("etag must change when the body changes")
	}
	if err := a.bucket.deleteIfMatch(ctx, key, currentEtag); err != nil {
		t.Fatalf("matching etag delete: %v", err)
	}
	w.has(key, false)
}

func webAssignment() membership {
	return membership{Marker: "assigned/" + webRole, Role: webRole, RoleID: "role-web", Used: true}
}

func accountFromStore(store fakeS3) *account {
	a := &account{objects: map[string]object{}, verdicts: map[string]verdict{}}
	for k, v := range store {
		if v == "S3 IS DOWN" {
			continue
		}
		a.objects[k] = object{data: []byte(v), found: true}
	}
	for _, disk := range []int{1, 2} {
		if key := instanceFile("i-1", installFile(disk)); !a.objects[key].found {
			a.objects[key] = object{data: []byte(testInstall("one:1", "two:1")), found: true}
		}
	}
	return a
}

// testPairs is what checkSelectedInstallDisks finds with the default images.
func testPairs(w *world) [2]installation {
	pair, err := parseInstallation("test", []byte(testInstall(w.one, w.two)))
	if err != nil {
		w.t.Fatal(err)
	}
	return [2]installation{pair, pair}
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
		id:     "i-1",
		member: webAssignment(),
		known:  true,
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
		roleFile(webRole):                    "DEFINITION=web",
		"definitions/default/definition.env": "STAGE1_IMAGE=x\nSTAGE2_IMAGE=y\n",
		"definitions/web/definition.env":     "STAGE2_IMAGE=web\n",
		"instances/i-1/disk1/definition.env": "",
	})
	nextboot := machine{
		id: "i-1", member: webAssignment(), known: false,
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
		id: "i-1", member: webAssignment(), instance: instance{bucket: fakeaws.Bucket, state: "running"},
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

func TestEvaluateOperatorE5MalformedInstallImage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const own = "instances/i-1/disk1/definition.env"
	a := accountFromStore(fakeS3{
		roleFile(webRole):                    "DEFINITION=web",
		"definitions/default/definition.env": "STAGE1_IMAGE=registry.example/one:1\nSTAGE2_IMAGE=registry.example/two:1\n",
		"definitions/web/definition.env":     "",
		own:                                  "STAGE2_IMAGE=--help\n",
	})
	install := machine{
		id: "i-1", member: webAssignment(), known: true,
		files: map[string]time.Time{
			"boot/disk0":    time.Now(),
			"disk1/install": time.Now(),
		},
		status: parseStatus([]byte(statusBody(runs, "disk0", "img1", ""))),
	}
	state, errs, _, err := a.evaluateOperator(ctx, install)
	if err != nil || state != 0 || len(errs) != 1 {
		t.Fatalf("unheld install: state=%d errs=%v err=%v", state, errs, err)
	}
	for _, sub := range []string{own, "STAGE2_IMAGE", "--help", "command-line flag"} {
		if !strings.Contains(errs[0], sub) {
			t.Fatalf("errs[0]=%q want %q", errs[0], sub)
		}
	}

	held := install
	held.hold = true
	held.files = map[string]time.Time{
		"hold":          time.Now(),
		"boot/disk0":    time.Now(),
		"disk1/install": time.Now(),
	}
	state, errs, _, err = a.evaluateOperator(ctx, held)
	if err != nil || state != 1 || len(errs) != 1 {
		t.Fatalf("held install: state=%d errs=%v err=%v", state, errs, err)
	}
	if !strings.Contains(errs[0], own) || !strings.Contains(errs[0], "STAGE2_IMAGE") {
		t.Fatalf("held errs=%v", errs)
	}
}

func TestOperatorClearHoldMalformedInstallImage(t *testing.T) {
	w := newWorld(t)
	const own = "instances/i-1/disk1/definition.env"
	w.write("instances/i-1/status", statusBody(runs, "disk0", "img1", ""))
	w.write("instances/i-1/boot/disk0", "")
	w.write("instances/i-1/disk1/install", "")
	w.write("instances/i-1/hold", "")
	w.write(own, "STAGE1_IMAGE=registry.example/one:1\nSTAGE2_IMAGE=--help\n")
	before := w.bucket()
	w.Calls()
	w.refused("instance clear-hold i-1 --reboot --yes", own, "STAGE2_IMAGE", "command-line flag", "nothing was written")
	if !maps.Equal(w.bucket(), before) {
		t.Fatal("bucket changed on refusal")
	}
	for _, c := range w.Calls() {
		if strings.HasPrefix(c, "ec2:RebootInstances") || strings.HasPrefix(c, "s3:PutObject") || strings.HasPrefix(c, "s3:DeleteObject") {
			t.Fatalf("wrote or rebooted on refusal: %v", w.Calls())
		}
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
		id: "i-1", member: webAssignment(), instance: instance{bucket: fakeaws.Bucket, state: "running"},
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
	inst := instance{state: "running", bucket: fakeaws.Bucket}
	m := machine{
		id: "i-1", instance: inst, member: webAssignment(), known: true,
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
		id: "i-1", member: webAssignment(), known: true, hold: true,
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
		id: "i-1", member: webAssignment(), known: true, hold: true,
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
		id: "i-1", member: webAssignment(), known: true, hold: false,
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

func TestBrokenAssignmentCannotSupplySettings(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"] = fakeaws.New("web")
	w.webTemplate("STAGE2_IMAGE=web:2")
	w.write("used/i-1", "not empty")
	w.write(ownDisk2, "DEFINITION=web")
	w.Fail = func(call string) (int, string) {
		if strings.HasSuffix(call, "/definition.env") {
			t.Errorf("read settings despite invalid claim: %s", call)
		}
		return 0, ""
	}
	r := w.show("i-1")
	if r["DISK1_DEFINITION"] != nil || r["DISK2_DEFINITION"] != nil || r["DISK1_STAGE2_IMAGE"] != nil || r["DISK2_STAGE2_IMAGE"] != nil {
		t.Fatalf("invalid claim inherited settings: %v", r)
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
	m, err := a.machineOf(ctx, "i-1", instance{bucket: fakeaws.Bucket}, true, files)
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
	m, err = a2.machineOf(ctx, "i-1", instance{bucket: fakeaws.Bucket}, true, files)
	if err != nil || m.status.word != "" {
		t.Fatalf("malformed: err=%v status=%+v", err, m.status)
	}
}

func operatorMachine(t *testing.T, w *world, extra ...func(*world)) (context.Context, *account, machine) {
	t.Helper()
	ctx := context.Background()
	for _, fn := range extra {
		fn(w)
	}
	a, err := openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	machines, err := a.look(ctx, []string{"i-1"})
	if err != nil {
		t.Fatal(err)
	}
	return ctx, a, machines[0]
}

func TestOperatorRequestPreview(t *testing.T) {
	t.Parallel()
	a := accountFromStore(fakeS3{
		roleFile(webRole):                    "DEFINITION=default",
		"definitions/default/definition.env": "STAGE1_IMAGE=x\nSTAGE2_IMAGE=y\n",
		"instances/i-1/disk1/definition.env": "DEFINITION=default\n",
	})
	ctx := context.Background()
	base := machine{
		id: "i-1", member: webAssignment(), known: true,
		files: map[string]time.Time{
			"hold":                 time.Now(),
			"boot/disk1":           time.Now(),
			"boot/bad":             time.Now(),
			"disk2/install":        time.Now(),
			"disk1/nextboot":       time.Now(),
			"disk2/nextboot":       time.Now(),
			"status":               time.Now(),
			"disk1/definition.env": time.Now(),
			"stray":                time.Now(),
		},
		status: parseStatus([]byte(statusBody(runs, "disk0", "img1", ""))),
	}
	req := operatorRequest{boot: 0, install: 1, nextboot: 1}
	preview := previewOperatorRequest(base, req)
	if _, ok := preview.files["hold"]; ok {
		t.Fatal("hold should be gone from preview")
	}
	for _, k := range []string{"boot/disk1", "boot/bad", "disk2/install", "disk2/nextboot"} {
		if _, ok := preview.files[k]; ok {
			t.Fatalf("preview still has %s", k)
		}
	}
	for _, k := range []string{"status", "disk1/definition.env", "stray"} {
		if _, ok := preview.files[k]; !ok {
			t.Fatalf("preview dropped %s: %v", k, preview.files)
		}
	}
	state, errs, _, err := a.evaluateOperator(ctx, preview)
	if err != nil || state != 6 || len(errs) != 0 {
		t.Fatalf("preview state=%d errs=%v err=%v", state, errs, err)
	}
}

func TestOperatorWriteRepairsAndOrders(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(runs, "disk0", "img1", ""))
	w.write("instances/i-1/disk1/definition.env", "DEFINITION=default\n")
	w.write("instances/i-1/hold", "")
	w.write("instances/i-1/boot/disk2", "")
	w.write("instances/i-1/boot/typo", "")
	w.write("instances/i-1/disk2/nextboot", "")
	w.write("instances/i-1/disk2/install", "")
	ctx, a, m := operatorMachine(t, w)
	req := operatorRequest{boot: 0, install: 1, nextboot: 1, pairs: testPairs(w)}
	if _, err := a.writeOperatorRequest(ctx, m, req); err != nil {
		t.Fatal(err)
	}
	calls := w.Calls()
	var got []string
	for _, c := range calls {
		if strings.HasPrefix(c, "s3:PutObject instances/i-1/") || strings.HasPrefix(c, "s3:DeleteObject instances/i-1/") {
			got = append(got, c)
		}
	}
	want := []string{
		"s3:PutObject instances/i-1/boot/disk0",
		"s3:DeleteObject instances/i-1/boot/disk2",
		"s3:DeleteObject instances/i-1/boot/typo",
		"s3:DeleteObject instances/i-1/disk2/nextboot",
		"s3:PutObject instances/i-1/disk1/nextboot",
		"s3:DeleteObject instances/i-1/disk2/install",
		"s3:PutObject instances/i-1/disk1/install",
		"s3:DeleteObject instances/i-1/hold",
	}
	if len(got) != len(want) {
		t.Fatalf("calls %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("call %d got %q want %q\nall %v", i, got[i], want[i], got)
		}
	}
}

func TestOperatorWriteFailedPutPreservesBootMarker(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.aged("instances/i-1/status", statusBody(starts, "disk1", "a", "b"), 2*time.Hour)
	w.write("instances/i-1/disk1/definition.env", "DEFINITION=default\n")
	w.write("instances/i-1/disk2/definition.env", "DEFINITION=default\n")
	w.write("instances/i-1/boot/disk2", "")
	ctx, a, m := operatorMachine(t, w)
	w.Calls()
	w.Fail = func(call string) (int, string) {
		if call == "s3:PutObject instances/i-1/boot/disk0" {
			return http.StatusForbidden, "AccessDenied"
		}
		return 0, ""
	}
	req := operatorRequest{boot: 0, install: 1, nextboot: 1, pairs: testPairs(w)}
	_, err := a.writeOperatorRequest(ctx, m, req)
	if err == nil || !strings.Contains(err.Error(), "do not reboot") {
		t.Fatalf("want write failure, got %v", err)
	}
	w.has("instances/i-1/boot/disk2", true)
	w.has("instances/i-1/boot/disk0", false)
	for _, c := range w.Calls() {
		if strings.HasPrefix(c, "s3:DeleteObject instances/i-1/boot/") {
			t.Fatalf("must not delete boot markers before a successful put: %v", w.Calls())
		}
	}
	w.Fail = nil
	w.refused("workflow deploy i-1 --definition default", "pick a disk")
	w.refused("workflow deploy i-1 --definition default --yes", "pick a disk")
	w.refused("instance install i-1 --disk 2", "--yes")
}

func TestOperatorStrayReportListedDeniedGetObject(t *testing.T) {
	reportTrap := func(w *world) {
		w.Fail = func(call string) (int, string) {
			if call == "s3:GetObject instances/i-1/report" {
				w.t.Fatalf("operator paths must not read report: %s", call)
			}
			return 0, ""
		}
	}
	setup := func(w *world) {
		w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
		w.write("instances/i-1/boot/disk1", "")
		w.write("instances/i-1/report", "2026-01-01T00:00:00Z abc left\n")
	}
	t.Run("show warns E7 and does not read report", func(t *testing.T) {
		w := newWorld(t)
		setup(w)
		reportTrap(w)
		out := w.ok("instance show i-1", "report:", "nothing reads")
		if strings.Count(out, "nothing reads an object with this name") != 1 {
			t.Fatalf("want 1 E7 warning for report in:\n%s", out)
		}
	})
	t.Run("workflow boot no-wait does not read report", func(t *testing.T) {
		w := newWorld(t)
		setup(w)
		reportTrap(w)
		w.Calls()
		w.ok("workflow boot i-1 --disk 1 --no-wait", "workflow watch")
	})
	t.Run("denied status read fails loud", func(t *testing.T) {
		w := newWorld(t)
		w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
		w.write("instances/i-1/boot/disk1", "")
		w.Fail = func(call string) (int, string) {
			if call == "s3:GetObject instances/i-1/status" {
				return http.StatusForbidden, "AccessDenied"
			}
			return 0, ""
		}
		w.fails("instance show i-1", "AccessDenied")
	})
}

func TestOperatorWriteFailedPutTransientDualBootFailsSafe(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", "img2"))
	w.write("instances/i-1/boot/disk1", "")
	ctx, a, m := operatorMachine(t, w)
	w.Calls()
	w.Fail = func(call string) (int, string) {
		if call == "s3:DeleteObject instances/i-1/boot/disk1" {
			return http.StatusForbidden, "AccessDenied"
		}
		return 0, ""
	}
	req := operatorRequest{boot: 2}
	_, err := a.writeOperatorRequest(ctx, m, req)
	if err == nil || !strings.Contains(err.Error(), "do not reboot") {
		t.Fatalf("want write failure, got %v", err)
	}
	w.has("instances/i-1/boot/disk2", true)
	w.has("instances/i-1/boot/disk1", true)
	machines, err := a.look(ctx, []string{"i-1"})
	if err != nil {
		t.Fatal(err)
	}
	state, errs, _, evalErr := a.evaluateOperator(ctx, machines[0])
	if evalErr != nil {
		t.Fatal(evalErr)
	}
	if state != 0 || len(errs) == 0 || !strings.Contains(errs[0], "boot/") {
		t.Fatalf("dual boot markers must be invalid: state=%d errs=%v", state, errs)
	}
}

func TestOperatorWriteRefusesE4E6(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
	w.write("instances/i-1/disk1/definition.env", "DEFINITION=default\n")
	a, err := openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	machines, err := a.look(ctx, []string{"i-1"})
	if err != nil {
		t.Fatal(err)
	}
	m := machines[0]
	w.Calls()

	if _, err := a.writeOperatorRequest(ctx, m, operatorRequest{boot: 1}); err == nil || !strings.Contains(err.Error(), "do not reboot") {
		t.Fatalf("E4 boot disk1: err=%v", err)
	}
	if calls := w.Calls(); len(calls) != 0 {
		t.Fatalf("E4 wrote anyway: %v", calls)
	}

	w.Instances["i-1"].Volumes = []string{"/dev/xvda", "/dev/sdb"}
	w.write("instances/i-1/boot/disk2", "")
	machines, err = a.look(ctx, []string{"i-1"})
	if err != nil {
		t.Fatal(err)
	}
	m = machines[0]
	w.Calls()
	if _, err := a.writeOperatorRequest(ctx, m, operatorRequest{boot: 2}); err == nil {
		t.Fatal("E6 boot disk2 without volume")
	}
	if calls := w.Calls(); len(calls) != 0 {
		t.Fatalf("E6 wrote anyway: %v", calls)
	}
}

func TestOperatorWritePreservesSettings(t *testing.T) {
	w := newWorld(t)
	status := statusBody(starts, "disk1", "img1", "")
	w.write("instances/i-1/status", status)
	w.write("instances/i-1/disk1/definition.env", "DEFINITION=web\nSTAGE2_IMAGE=keep\n")
	w.write("instances/i-1/boot/disk1", "")
	ctx, a, m := operatorMachine(t, w)
	w.Calls()
	if _, err := a.writeOperatorRequest(ctx, m, operatorRequest{boot: 1}); err != nil {
		t.Fatal(err)
	}
	if body, ok := w.bucket()["instances/i-1/status"]; !ok || body != status {
		t.Fatalf("status changed: %q", body)
	}
	if body, ok := w.bucket()["instances/i-1/disk1/definition.env"]; !ok || !strings.Contains(body, "keep") {
		t.Fatalf("definition changed: %q", body)
	}
}

func TestOperatorWriteRefreshesBoot(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	w.aged("instances/i-1/boot/disk1", "", time.Hour)
	ctx, a, m := operatorMachine(t, w)
	w.Calls()
	if _, err := a.writeOperatorRequest(ctx, m, operatorRequest{boot: 1}); err != nil {
		t.Fatal(err)
	}
	calls := w.Calls()
	if len(calls) != 1 || calls[0] != "s3:PutObject instances/i-1/boot/disk1" {
		t.Fatalf("boot refresh calls %v", calls)
	}
}

func TestOperatorWriteReadbackFail(t *testing.T) {
	for _, change := range []string{"conflicting boot", "missing boot", "changed status", "denied list"} {
		t.Run(change, func(t *testing.T) {
			w := newWorld(t)
			w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
			ctx, a, m := operatorMachine(t, w)
			req := operatorRequest{boot: 1}
			if change == "missing boot" {
				req.boot = 0
			}
			// Change the bucket between the write and the fresh listing.
			wrote := false
			w.Fail = func(call string) (int, string) {
				if call == "s3:PutObject instances/i-1/"+bootMark(req.boot) {
					wrote = true
				}
				if call == "s3:ListBucket" && wrote {
					wrote = false
					switch change {
					case "conflicting boot":
						w.write("instances/i-1/boot/disk2", "")
					case "missing boot":
						if err := os.Remove(filepath.Join(w.Dir, "instances/i-1/boot/disk0")); err != nil {
							t.Error(err)
						}
					case "changed status":
						w.write("instances/i-1/status", statusBody(stays, "disk0", "", ""))
					case "denied list":
						return http.StatusForbidden, "AccessDenied"
					}
				}
				return 0, ""
			}
			_, err := a.writeOperatorRequest(ctx, m, req)
			if err == nil || !strings.Contains(err.Error(), "do not reboot") {
				t.Fatalf("want readback failure, got %v", err)
			}
			calls := w.Calls()
			if len(calls) != 1 || calls[0] != "s3:PutObject instances/i-1/"+bootMark(req.boot) {
				t.Fatalf("expected one write before readback, got %v", calls)
			}
		})
	}
}

func operatorInstallCall(t *testing.T, ids []string, req operatorRequest, yes, reboot bool) error {
	t.Helper()
	ctx := context.Background()
	a, err := openAccount(ctx, fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	c := &call{
		account: a,
		out:     io.Discard,
		args:    ids,
		typed:   "ec2-install-boot test",
		yes:     yes,
		reboot:  reboot,
	}
	return c.executeOperatorRequest(ctx, req)
}

func TestOperatorInstallInactiveDiskNextboot(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	w.write("instances/i-1/disk1/definition.env", "DEFINITION=default\n")
	w.write("instances/i-1/disk2/definition.env", "DEFINITION=default\n")
	w.Calls()
	req := operatorRequest{boot: 0, install: 2, nextboot: 2}
	if err := operatorInstallCall(t, []string{"i-1"}, req, false, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.bucket()["instances/i-1/disk2/install"]; !ok {
		t.Fatal("disk2/install not written")
	}
	if _, ok := w.bucket()["instances/i-1/disk2/nextboot"]; !ok {
		t.Fatal("disk2/nextboot not written")
	}
}

func TestOperatorInstallBothDisks(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.write("instances/i-1/status", statusBody(runs, "disk0", "img1", "img2"))
	w.write("instances/i-1/disk1/definition.env", "DEFINITION=default\n")
	w.write("instances/i-1/disk2/definition.env", "DEFINITION=default\n")
	w.Calls()
	req := operatorRequest{boot: 0, install: 3, nextboot: 1}
	if err := operatorInstallCall(t, []string{"i-1"}, req, false, false); err != nil {
		t.Fatal(err)
	}
	b := w.bucket()
	for _, key := range []string{"instances/i-1/disk1/install", "instances/i-1/disk2/install", "instances/i-1/disk1/nextboot"} {
		if _, ok := b[key]; !ok {
			t.Fatalf("missing %s in %v", key, b)
		}
	}
}

func TestOperatorInstallMissingStatusBootRequestNeedsYes(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/boot/disk1", "")
	w.write("instances/i-1/disk1/definition.env", "DEFINITION=default\n")
	w.Calls()
	before := w.bucket()
	req := operatorRequest{boot: 0, install: 1, nextboot: 1}
	err := operatorInstallCall(t, []string{"i-1"}, req, false, false)
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("want --yes refusal, err=%v", err)
	}
	if !maps.Equal(w.bucket(), before) {
		t.Fatal("bucket changed without --yes")
	}
	for _, c := range w.Calls() {
		if strings.HasPrefix(c, "ec2:RebootInstances") {
			t.Fatalf("rebooted on refusal: %v", w.Calls())
		}
	}
}

func TestOperatorInstallNeedsYesWipeRunning(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
	w.write("instances/i-1/disk1/definition.env", "DEFINITION=default\n")
	w.Calls()
	before := w.bucket()
	req := operatorRequest{boot: 0, install: 1, nextboot: 1}
	err := operatorInstallCall(t, []string{"i-1"}, req, false, false)
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("want --yes refusal, err=%v", err)
	}
	if !maps.Equal(w.bucket(), before) {
		t.Fatal("bucket changed without --yes")
	}
}

func TestOperatorInstallNeedsYesNoNextbootWhileOSRuns(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", "img2"))
	w.write("instances/i-1/disk2/definition.env", "DEFINITION=default\n")
	w.Calls()
	before := w.bucket()
	req := operatorRequest{boot: 0, install: 2, nextboot: 0}
	err := operatorInstallCall(t, []string{"i-1"}, req, false, false)
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("want --yes refusal, err=%v", err)
	}
	if !maps.Equal(w.bucket(), before) {
		t.Fatal("bucket changed without --yes")
	}
}

func TestOperatorInstallBatchBadDisk2BlocksAll(t *testing.T) {
	w := newWorld(t)
	w.addAssigned("i-2")
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.Instances["i-2"].Volumes = append(w.Instances["i-2"].Volumes, "/dev/sdc")
	for _, id := range []string{"i-1", "i-2"} {
		w.write("instances/"+id+"/status", statusBody(runs, "disk0", "img1", ""))
		w.write("instances/"+id+"/disk1/definition.env", "DEFINITION=default\n")
	}
	w.write("instances/i-2/disk2/definition.env", "STAGE2_IMAGE="+w.two+"x\n")
	w.Calls()
	before := w.bucket()
	req := operatorRequest{boot: 0, install: 3, nextboot: 1}
	err := operatorInstallCall(t, []string{"i-1", "i-2"}, req, true, true)
	if err == nil || !strings.Contains(err.Error(), "i-2: disk 2: the registry does not give the image "+w.two+"x") || strings.Contains(err.Error(), "i-1:") {
		t.Fatalf("want only i-2 refused for bad disk 2 image, got %v", err)
	}
	w.rebooted("batch with a bad image")
	if after := w.bucket(); !maps.Equal(after, before) {
		t.Fatalf("batch wrote anyway:\nbefore %v\nafter %v", before, after)
	}
}

func TestOperatorInstallRefusedNoReboot(t *testing.T) {
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(runs, "disk0", "img1", ""))
	w.write("instances/i-1/disk1/definition.env", "DEFINITION=default\n")
	w.Calls()
	req := operatorRequest{boot: 0, install: 2, nextboot: 2}
	err := operatorInstallCall(t, []string{"i-1"}, req, true, true)
	if err == nil || !strings.Contains(err.Error(), "nothing was written") {
		t.Fatalf("E6 refusal err=%v", err)
	}
	for _, c := range w.Calls() {
		if strings.HasPrefix(c, "ec2:RebootInstances") {
			t.Fatalf("rebooted on refusal: %v", w.Calls())
		}
	}
}

func TestReportAfterDefinitionSet(t *testing.T) {
	t.Run("unaffected machine invalid request", func(t *testing.T) {
		w := newWorld(t)
		w.addAssigned("i-2")
		w.write(definitionFile("web"), "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\n")
		w.write("definitions/db/definition.env", "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\n")
		w.write("instances/i-1/disk1/definition.env", "DEFINITION=web\n")
		w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
		w.write("instances/i-1/boot/disk1", "")
		w.write("instances/i-2/disk1/definition.env", "DEFINITION=db\n")
		w.write("instances/i-2/status", statusBody(starts, "disk1", "img1", ""))
		w.write("instances/i-2/boot/disk1", "")
		w.write("instances/i-2/boot/disk2", "")
		w.ok("definition set web --stage2-image="+w.two, "STAGE2_IMAGE")
	})

	t.Run("unheld invalid on affected", func(t *testing.T) {
		w := newWorld(t)
		w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
		w.write("instances/i-1/disk1/definition.env", "DEFINITION=web\n")
		w.write("instances/i-1/status", statusBody(runs, "disk0", "img1", ""))
		w.write("instances/i-1/boot/disk1", "")
		w.write("instances/i-1/boot/disk2", "")
		w.fails("definition set web --stage2-image="+w.two, "the change is already written", "instance show i-1", "boot/")
	})

	t.Run("held reports underlying error", func(t *testing.T) {
		w := newWorld(t)
		w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
		w.write("instances/i-1/disk1/definition.env", "DEFINITION=web\n")
		w.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
		w.write("instances/i-1/boot/disk1", "")
		w.write("instances/i-1/boot/disk2", "")
		w.write("instances/i-1/hold", "")
		w.ok("definition set web --stage2-image="+w.two, "warning:", "disk 1")
	})

	t.Run("default and disk2 install", func(t *testing.T) {
		w := newWorld(t)
		w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
		w.write("instances/i-1/status", statusBody(runs, "disk0", "img1", ""))
		w.webTemplate("STAGE1_IMAGE=" + w.one + "\n")
		w.write("instances/i-1/disk2/install", "")
		w.write("instances/i-1/boot/disk0", "")
		w.write(defaultFile, "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\nSTAGE2_SCRIPTS=missing.sh\n")
		w.fails("definition set default --kernel-options=quiet", "the change is already written", "missing.sh", "instance show i-1")
	})

	t.Run("post-write read failure", func(t *testing.T) {
		w := newWorld(t)
		w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + w.two + "\n")
		w.write("instances/i-1/disk1/definition.env", "DEFINITION=web\n")
		w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
		w.write("instances/i-1/boot/disk1", "")
		w.Fail = func(call string) (int, string) {
			if call == "s3:ListBucket" {
				return http.StatusForbidden, "AccessDenied"
			}
			return 0, ""
		}
		w.fails("definition set web --kernel-options=quiet", "the change is already written", "could not be read back", "AccessDenied")
		if !strings.Contains(w.bucket()["definitions/web/definition.env"], "KERNEL_OPTIONS=quiet") {
			t.Fatal("the read failure should occur after the write")
		}
	})
}

func TestReportAfterInstanceSet(t *testing.T) {
	t.Run("disk2 settings", func(t *testing.T) {
		w := newWorld(t)
		w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
		w.write("instances/i-1/status", statusBody(starts, "disk2", "", "img2"))
		w.write("instances/i-1/boot/disk2", "")
		w.write("instances/i-1/disk2/definition.env", "DEFINITION=default\n")
		w.ok("instance set i-1 --disk 2 --kernel-options=quiet", "KERNEL_OPTIONS", "Next boot: boots disk 2")
	})

	t.Run("unheld invalid after write", func(t *testing.T) {
		w := newWorld(t)
		w.write("instances/i-1/status", statusBody(runs, "disk0", "img1", ""))
		w.write("instances/i-1/boot/disk1", "")
		w.write("instances/i-1/boot/disk2", "")
		w.write("instances/i-1/disk1/definition.env", "DEFINITION=default\n")
		w.fails("instance set i-1 --disk 1 --kernel-options=quiet", "the change is already written", "boot/", "instance show i-1")
		if !strings.Contains(w.bucket()["instances/i-1/disk1/definition.env"], "KERNEL_OPTIONS=quiet") {
			t.Fatal("settings should be written before readback failure")
		}
	})

	t.Run("held invalid becomes warning", func(t *testing.T) {
		w := newWorld(t)
		w.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
		w.write("instances/i-1/boot/disk1", "")
		w.write("instances/i-1/boot/disk2", "")
		w.write("instances/i-1/hold", "")
		w.write("instances/i-1/disk1/definition.env", "DEFINITION=default\n")
		w.ok("instance set i-1 --disk 1 --kernel-options=quiet", "warning:", "disk 1", "Next boot: the memory OS stays (hold)")
	})

	t.Run("concurrent replacement stops batch", func(t *testing.T) {
		w := newWorld(t)
		w.addAssigned("i-2")
		wrote := false
		w.Fail = func(call string) (int, string) {
			if call == "s3:PutObject "+ownDisk1 {
				wrote = true
			}
			if wrote && call == "s3:ListBucket" {
				w.write(ownDisk1, "KERNEL_OPTIONS=other\n")
				wrote = false
			}
			return 0, ""
		}
		_, err := w.run("instance set i-1 i-2 --kernel-options=quiet", []string{"the change is already written", "instance show i-1", "Not done: i-2"})
		if status, _ := classify(err); status != http.StatusPreconditionFailed || strings.Contains(err.Error(), "Nothing was written") {
			t.Fatalf("misleading write conflict: %d %v", status, err)
		}
		w.has("instances/i-2/disk1/definition.env", false)
	})

	t.Run("denied list after write", func(t *testing.T) {
		w := newWorld(t)
		w.write("instances/i-1/disk1/definition.env", "DEFINITION=default\n")
		w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
		w.write("instances/i-1/boot/disk1", "")
		wrote := false
		w.Fail = func(call string) (int, string) {
			if call == "s3:PutObject "+ownDisk1 {
				wrote = true
			}
			if wrote && call == "s3:ListBucket" {
				return http.StatusForbidden, "AccessDenied"
			}
			return 0, ""
		}
		w.fails("instance set i-1 --kernel-options=quiet", "the change is already written", "could not be read back", "AccessDenied")
	})
}

func TestCheckOverdueInstall(t *testing.T) {
	w := newWorld(t)
	w.Instances["i-1"].Volumes = append(w.Instances["i-1"].Volumes, "/dev/sdc")
	w.write("instances/i-1/status", statusBody(runs, "disk0", "img1", "img2"))
	w.aged("instances/i-1/disk2/install", "", lateInstall+time.Minute)
	w.write("instances/i-1/boot/disk0", "")
	w.write("instances/i-1/disk2/definition.env", "DEFINITION=default\n")
	w.ok("check", "disk2/install was set", "Last status: runs disk0", "no errors in")

	w.write("instances/i-1/hold", "")
	w.Calls()
	out := w.ok("check")
	if strings.Contains(out, "disk2/install was set") {
		t.Fatalf("hold should suppress overdue install warning:\n%s", out)
	}
}

func TestReportAfterScriptSet(t *testing.T) {
	t.Run("script change on held machine", func(t *testing.T) {
		w := newWorld(t)
		w.write(defaultFile, "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\nSTAGE2_SCRIPTS=need.sh\n")
		w.write("scripts/need.sh", "#!/bin/sh\n")
		w.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
		w.write("instances/i-1/boot/disk1", "")
		w.write("instances/i-1/hold", "")
		local := filepath.Join(w.Dir, "fix.sh")
		if err := os.WriteFile(local, []byte("#!/bin/sh\necho fix\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		w.ok("script set need.sh "+local+" --yes", "written", "warning:", "disk 1")
	})
}

func TestScriptIgnoresStrayDefinitionEnv(t *testing.T) {
	scriptLocal := func(t *testing.T, content string) string {
		t.Helper()
		name := filepath.Join(t.TempDir(), "x")
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return name
	}
	const v1 = "#!/bin/sh\necho 1\n"
	const strayDef = "instances/i-1/notes/definition.env"

	t.Run("malformed stray does not block script delete", func(t *testing.T) {
		w := newWorld(t)
		w.write("scripts/fix.sh", v1)
		w.write(strayDef, "what\n")
		w.ok("script delete fix.sh", "deleted")
		w.has("scripts/fix.sh", false)
	})

	t.Run("denied get on stray does not block script set", func(t *testing.T) {
		w := newWorld(t)
		w.write("scripts/fix.sh", v1)
		w.write(strayDef, "STAGE2_SCRIPTS=fix.sh\n")
		w.Fail = func(call string) (int, string) {
			if call == "s3:GetObject "+strayDef {
				return http.StatusForbidden, "AccessDenied"
			}
			return 0, ""
		}
		const v2 = "#!/bin/sh\necho 2\n"
		w.ok("script set fix.sh "+scriptLocal(t, v2)+" --yes", "written")
	})

	t.Run("check still warns E7 for stray definition path", func(t *testing.T) {
		w := newWorld(t)
		w.write(defaultFile, "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\n")
		w.write("instances/i-1/status", statusBody(starts, "disk1", "img1", ""))
		w.write("instances/i-1/boot/disk1", "")
		w.write(strayDef, "DEFINITION=default\n")
		out := w.ok("check", "notes/definition.env", "nothing reads")
		if strings.Count(out, "notes/definition.env") < 1 {
			t.Fatalf("want E7 for stray definition path:\n%s", out)
		}
	})

	t.Run("malformed disk definition still blocks script delete", func(t *testing.T) {
		w := newWorld(t)
		w.write("scripts/fix.sh", v1)
		w.write(ownDisk1, "what\n")
		w.refused("script delete fix.sh", "cannot be read", ownDisk1)
	})
}
