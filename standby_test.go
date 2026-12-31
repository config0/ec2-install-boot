//go:build !stage1

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

const standbyRole = "data/db/server"

func standbyWorld(t *testing.T) *world {
	w := newWorld(t)
	w.Dir = t.TempDir()
	w.write(defaultFile, "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\n")
	w.Instances = map[string]*fakeaws.Instance{"i-1": fakeaws.New("")}
	w.Instances["i-1"].Tags[poolTag] = "unassigned"
	w.write(roleFile(standbyRole), "DEFINITION=default\n")
	w.write("teams/data/db/server/role-1.id", "")
	w.write(roleFile("other/app/client"), "DEFINITION=default\n")
	w.write("teams/other/app/client/role-2.id", "")
	return w
}

func standbyCall(t *testing.T, args ...string) *call {
	t.Helper()
	a, err := openAccount(t.Context(), fakeaws.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	return &call{account: a, out: io.Discard, args: args, yes: true}
}

func standbyFixture(w *world, id, pool string) {
	w.Instances[id] = fakeaws.New("")
	w.write(instanceFile(id, pool), "")
	w.aged(instanceFile(id, "hold"), "standby token", time.Minute)
	w.write(instanceFile(id, "status"), statusBody(stays, "disk0", "", ""))
}

func TestStandbyLaunchBeforeEnrollment(t *testing.T) {
	w := standbyWorld(t)
	report := statusBody(stays, "disk0", "", "")
	w.aged("instances/i-1/status", report, time.Minute)
	w.refused("standby enroll i-1", "already reported", "reboots i-1 once")
	w.ok("standby enroll i-1 --yes", "Hold retained", "i-1: rebooted")
	w.rebooted("enroll", "i-1")
	hold := w.bucket()["instances/i-1/hold"]
	w.ok("standby enroll i-1 --yes", "already enrolled")
	w.rebooted("a second enroll")
	var rows []struct {
		READY   bool
		PROBLEM string
	}
	w.json("standby list", &rows)
	if len(rows) != 1 || rows[0].READY || !strings.Contains(rows[0].PROBLEM, "status") {
		t.Fatalf("report before enrollment: %+v", rows)
	}
	w.refused("standby reserve i-1 unassigned/data --yes", "status")
	w.refused("standby assign data/db/server --id i-1 --yes", "status")
	w.refused("standby assign data/db/server --yes", "status")

	// Only S3's timestamp changes. The memory OS can report the same contents.
	w.aged("instances/i-1/status", report, -time.Second)
	w.json("standby list", &rows)
	if len(rows) != 1 || !rows[0].READY {
		t.Fatalf("report under hold: %+v", rows)
	}
	w.ok("standby reserve i-1 unassigned/data --yes")
	w.ok("standby assign data/db/server --id i-1 --yes")
	w.rebooted("reserve and assign")
	if w.bucket()["instances/i-1/hold"] != hold {
		t.Fatal("standby hold changed")
	}
}

// The memory OS of a direct assignment was up before the operator enrolled it. Only the report after the reboot of
// the enrollment allows Install.
func TestStandbyDirectEnrollmentAfterLaunch(t *testing.T) {
	w := standbyWorld(t)
	i := w.Instances["i-1"]
	delete(i.Tags, poolTag)
	i.Tags[roleIDTag] = "role-1"
	report := statusBody(stays, "disk0", "", "")
	w.aged("instances/i-1/status", report, time.Minute)
	i.Ping = time.Now()
	install := func() string { return strJSON(w.show("i-1")["INSTALL_CHOICES"].([]any)[0].(map[string]any)["refusal"]) }

	w.ok("standby enroll i-1 --yes", "Hold retained", "i-1: rebooted")
	w.rebooted("enroll", "i-1")
	hold := w.bucket()["instances/i-1/hold"]
	if why := install(); !strings.Contains(why, "not complete") {
		t.Fatalf("install before the report under hold: %s", why)
	}
	w.ok("standby enroll i-1 --yes", "already enrolled")
	w.rebooted("a second enroll")

	w.aged("instances/i-1/hold", hold, 3*time.Second)
	w.aged("instances/i-1/status", report, 2*time.Second)
	i.Ping = time.Now()
	if why := install(); why != "" {
		t.Fatalf("install after the report under hold: %s", why)
	}
	if w.bucket()["instances/i-1/hold"] != hold {
		t.Fatal("standby hold changed")
	}
}

func TestStandbyEnrollmentReboot(t *testing.T) {
	report := statusBody(stays, "disk0", "", "")
	const status, hold = "instances/i-1/status", "instances/i-1/hold"
	for _, tc := range []struct {
		name, at  string // the call that the report or the change comes with
		do        func(w *world)
		old, fail bool
		reboots   int
	}{
		{name: "no report"},
		{name: "report before hold", at: "s3:PutObject " + hold, reboots: 1,
			do: func(w *world) { w.aged(status, report, time.Second) }},
		// The first report lands after the membership listing, while Go verifies the new marker.
		{name: "report during verification at the time of hold", at: "s3:GetObject instances/i-1/unassigned", reboots: 1,
			do: func(w *world) {
				w.write(status, report)
				at, err := os.Stat(filepath.Join(w.Dir, hold))
				if err != nil {
					t.Error(err)
					return
				}
				if err := os.Chtimes(filepath.Join(w.Dir, status), at.ModTime(), at.ModTime()); err != nil {
					t.Error(err)
				}
			}},
		{name: "report after hold", old: true, at: "s3:PutObject instances/i-1/unassigned",
			do: func(w *world) { w.aged(status, report, -time.Second) }},
		{name: "emergency hold", old: true, fail: true, at: "s3:PutObject instances/i-1/unassigned",
			do: func(w *world) { w.write(hold, "hold emergency") }},
		{name: "new standby hold", old: true, fail: true, at: "s3:PutObject instances/i-1/unassigned",
			do: func(w *world) { w.write(hold, "standby other") }},
		{name: "conflict", old: true, fail: true, at: "s3:PutObject instances/i-1/unassigned",
			do: func(w *world) { w.write("instances/i-1/unassigned/data", "") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := standbyWorld(t)
			if tc.old {
				w.aged(status, report, time.Minute)
			}
			w.Fail = func(call string) (int, string) {
				if call == tc.at {
					tc.do(w)
				}
				return 0, ""
			}
			if tc.fail {
				w.fails("standby enroll i-1 --yes", "could not verify")
			} else {
				w.ok("standby enroll i-1 --yes")
			}
			w.rebooted(tc.name, slices.Repeat([]string{"i-1"}, tc.reboots)...)
		})
	}
}

func TestStandbyEnrollmentRebootRefused(t *testing.T) {
	w := standbyWorld(t)
	w.aged("instances/i-1/status", statusBody(stays, "disk0", "", ""), time.Minute)
	deny := "ec2:RebootInstances(dry run) i-1"
	w.Fail = func(call string) (int, string) {
		if call == deny {
			return http.StatusForbidden, "UnauthorizedOperation"
		}
		return 0, ""
	}
	w.refused("standby enroll i-1 --yes", "nothing was enrolled", "UnauthorizedOperation")

	// The check passed, and EC2 refuses the reboot itself. The enrollment stays.
	deny = "ec2:RebootInstances i-1"
	w.fails("standby enroll i-1 --yes", "i-1: unassigned. Hold retained", "is enrolled", "did not confirm the reboot",
		"aws ec2 reboot-instances --instance-ids i-1", "UnauthorizedOperation")
	w.has("instances/i-1/unassigned", true)
	w.has("instances/i-1/hold", true)
	w.has("membership.lock", false)
	w.Fail = nil
	w.Calls()
	w.refused("standby reserve i-1 unassigned/data --yes", "newer than the standby hold")
	w.ok("standby enroll i-1 --yes", "already enrolled")
	w.rebooted("a second enroll")
}

func TestStandbyDirectEnrollmentDuringLaunch(t *testing.T) {
	w := standbyWorld(t)
	tags := w.Instances["i-1"].Tags
	delete(tags, poolTag)
	tags[roleIDTag] = "role-1"
	report := statusBody(stays, "disk0", "", "") + "missing membership under instances/i-1/\n"
	w.Fail = func(call string) (int, string) {
		if call == "s3:GetObject used/i-1" {
			objects := w.bucket()
			_, claimed := objects["used/i-1"]
			_, assigned := objects["instances/i-1/assigned/"+standbyRole]
			if claimed && !assigned {
				w.aged("instances/i-1/status", report, -time.Second)
			}
		}
		return 0, ""
	}
	w.ok("standby enroll i-1 --yes")
	w.rebooted("a first report under hold")
	if w.bucket()["instances/i-1/status"] != report {
		t.Fatal("missing launch report during claim")
	}
	for _, key := range []string{"used/i-1", "instances/i-1/hold", "instances/i-1/prepare", "instances/i-1/assigned/" + standbyRole} {
		w.has(key, true)
	}
}

func TestStandbyReportAfterHold(t *testing.T) {
	at := time.Unix(100, 0)
	hold := object{found: true, etag: "hold"}
	report := object{found: true, etag: "report"}
	h := entry{key: "instances/i-1/hold", modified: at, etag: hold.etag}
	r := entry{key: "instances/i-1/status", modified: at.Add(time.Millisecond), etag: report.etag}
	if !standbyReportAfterHold("i-1", []entry{h, r}, hold, report) {
		t.Fatal("later status in the same second was ignored")
	}
	for _, entries := range [][]entry{
		{h}, {r},
		{h, {key: r.key, modified: at, etag: r.etag}},
		{{key: h.key, etag: h.etag}, r},
		{h, {key: r.key, etag: r.etag}},
		{{key: h.key, modified: at, etag: "different"}, r},
	} {
		if standbyReportAfterHold("i-1", entries, hold, report) {
			t.Errorf("accepted incomplete or stale listing: %+v", entries)
		}
	}
}

func TestStandbyIncompleteFleet(t *testing.T) {
	w := standbyWorld(t)
	standbyFixture(w, "i-1", "unassigned/"+standbyRole)
	standbyFixture(w, "i-2", "unassigned")
	deny := "s3:GetObject used/i-2"
	w.Fail = func(call string) (int, string) {
		if call == deny {
			return http.StatusForbidden, "AccessDenied"
		}
		return 0, ""
	}
	var rows []struct {
		INSTANCE_ID, PROBLEM string
		READY                bool
	}
	w.json("standby list", &rows)
	if len(rows) != 2 || rows[0].INSTANCE_ID != "i-1" || !rows[0].READY ||
		rows[1].INSTANCE_ID != "i-2" || rows[1].READY || !strings.Contains(rows[1].PROBLEM, "used/i-2") {
		t.Fatalf("incomplete evidence: %+v", rows)
	}
	w.refused("standby assign data/db/server --yes", "used/i-2")
	for _, deny = range []string{"ec2:DescribeInstances", "s3:ListBucket"} {
		w.fails("standby list", "AccessDenied")
		w.refused("standby assign data/db/server --yes", "AccessDenied")
	}
}

func TestStandbyListBeforeClaimRead(t *testing.T) {
	w := standbyWorld(t)
	describes := 0
	w.Fail = func(call string) (int, string) {
		if call == "ec2:DescribeInstances" {
			describes++
			if describes == 2 { // The fleet was discovered, but inspecting the launch failed.
				return http.StatusForbidden, "AccessDenied"
			}
		}
		return 0, ""
	}
	var rows []map[string]any
	w.json("standby list", &rows)
	if len(rows) != 1 || rows[0]["USED"] != nil || rows[0]["ENROLLABLE"] != false ||
		rows[0]["READY"] != false || !strings.Contains(strJSON(rows[0]["PROBLEM"]), "AccessDenied") {
		t.Fatalf("unread claim: %v", rows)
	}
}

func TestStandbyListUnreadableCatalog(t *testing.T) {
	w := standbyWorld(t)
	standbyFixture(w, "i-2", "unassigned")
	denyCatalog := true
	w.Fail = func(call string) (int, string) {
		if call == "s3:ListBucket" && denyCatalog {
			denyCatalog = false // Only the role catalog listing fails.
			return http.StatusForbidden, "AccessDenied"
		}
		return 0, ""
	}
	var rows []map[string]any
	w.json("standby list", &rows)
	if len(rows) != 2 {
		t.Fatalf("standby rows: %v", rows)
	}
	for _, row := range rows {
		if row["ENROLLABLE"] != false || row["READY"] != false || !strings.Contains(strJSON(row["PROBLEM"]), "teams/") {
			t.Fatalf("unverified role catalog: %v", row)
		}
	}
}

func TestStandbyBlockedEnrollment(t *testing.T) {
	for _, bad := range []string{"bucket", "hold", "disk1/definition.env", "catalog", "definition", "status"} {
		t.Run(bad, func(t *testing.T) {
			w := standbyWorld(t)
			tags := w.Instances["i-1"].Tags
			w.write("instances/i-1/status", statusBody(stays, "disk0", "", ""))
			switch bad {
			case "bucket":
				tags[bucketTag] = "other"
			case "hold":
				w.write("instances/i-1/hold", "standby interrupted")
			case "catalog":
				w.write("teams/data/db/server/role-3.id", "")
			case "definition":
				delete(tags, poolTag)
				tags[roleIDTag] = "role-1"
				w.write(roleFile(standbyRole), "DEFINITION=missing\n")
			default:
				w.write(instanceFile("i-1", bad), "")
			}
			var rows []map[string]any
			w.json("standby list", &rows)
			if len(rows) != 1 || rows[0]["ENROLLABLE"] != false || rows[0]["READY"] != false || strJSON(rows[0]["PROBLEM"]) == "" {
				t.Fatalf("blocked launch: %v", rows)
			}
			w.refused("standby enroll i-1 --yes")
		})
	}
}

func TestStandbyLifecycle(t *testing.T) {
	w := standbyWorld(t)
	ctx := t.Context()
	c := standbyCall(t, "i-1")
	check := func(fn func(context.Context, *call) error, args ...string) {
		t.Helper()
		c.args = args
		c.yes = false
		before := w.bucket()
		var r refusal
		if err := fn(ctx, c); !errors.As(err, &r) || !r.yes || !strings.Contains(r.msg, "i-1") || !maps.Equal(before, w.bucket()) {
			t.Fatalf("confirmation %v: %v, bucket %v", args, err, w.bucket())
		}
		c.yes = true
		if err := fn(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	check(standbyEnroll, "i-1")
	hold := w.bucket()["instances/i-1/hold"]
	if err := standbyEnroll(ctx, c); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hold, "standby ") {
		t.Fatal(hold)
	}
	if err := standbyAssign(ctx, standbyCall(t, standbyRole, "i-1")); err == nil || !strings.Contains(err.Error(), "status") {
		t.Fatal(err)
	}
	w.aged("instances/i-1/status", statusBody(stays, "disk0", "", ""), -time.Second)
	w.Instances["i-1"].Tags[roleIDTag] = "role-2"
	check(standbyReserve, "i-1", "unassigned/data")
	if err := standbyAssign(ctx, standbyCall(t, "other/app/client", "i-1")); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatal(err)
	}
	check(standbyAssign, standbyRole)
	w.has("instances/i-1/unassigned/data", false)
	for _, key := range []string{"used/i-1", "instances/i-1/assigned/" + standbyRole, "instances/i-1/prepare"} {
		w.has(key, true)
		if w.bucket()[key] != "" {
			t.Fatal(key)
		}
	}
	before := w.bucket()
	if before["instances/i-1/hold"] != hold {
		t.Fatal("hold changed")
	}
	if err := standbyEnroll(ctx, standbyCall(t, "i-1")); err != nil {
		t.Fatal(err)
	}
	if err := standbyReserve(ctx, standbyCall(t, "i-1", "unassigned")); err == nil || !maps.Equal(before, w.bucket()) {
		t.Fatal("assigned ID reused")
	}
}

func TestStandbyLaunchPlacement(t *testing.T) {
	for _, tc := range []struct {
		pool, role string
		valid      bool
	}{
		{"-", "-", false}, {"", "-", false}, {"unassigned", "", false}, {"unassigned", "role-1", false}, {"unassigned/data/", "-", false}, {"unassigned/missing", "-", false}, {"-", "role-9", false}, {"-", "role-1", true},
	} {
		t.Run(tc.pool+"_"+tc.role, func(t *testing.T) {
			w := standbyWorld(t)
			tags := w.Instances["i-1"].Tags
			delete(tags, poolTag)
			if tc.pool != "-" {
				tags[poolTag] = tc.pool
			}
			if tc.role != "-" {
				tags[roleIDTag] = tc.role
			}
			var rows []map[string]any
			w.json("standby list", &rows)
			if len(rows) != 1 || rows[0]["ENROLLABLE"] != tc.valid || rows[0]["READY"] != false ||
				!strings.Contains(strJSON(rows[0]["PROBLEM"]), "missing membership") {
				t.Fatalf("launch placement: %v", rows)
			}
			before := w.bucket()
			err := standbyEnroll(t.Context(), standbyCall(t, "i-1"))
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
				w.has("used/i-1", true)
				w.has("instances/i-1/prepare", true)
				w.has("instances/i-1/assigned/"+standbyRole, true)
			} else if err == nil || !maps.Equal(before, w.bucket()) {
				t.Fatalf("invalid placement: %v", err)
			}
		})
	}
}

func TestStandbyListAndSelection(t *testing.T) {
	w := standbyWorld(t)
	w.PageSize = 2
	standbyFixture(w, "i-2", "unassigned")
	standbyFixture(w, "i-3", "unassigned/"+standbyRole)
	standbyFixture(w, "i-4", "unassigned/"+standbyRole)
	standbyFixture(w, "i-5", "unassigned/data")
	w.write("instances/i-5/hold", "hold emergency")
	w.write("used/i-6", "")
	if err := standbyAssign(t.Context(), standbyCall(t, standbyRole)); err != nil {
		t.Fatal(err)
	}
	c := standbyCall(t)
	var out strings.Builder
	c.json, c.out = true, &out
	if err := standbyList(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		INSTANCE_ID, ROLE, ROLE_ID, PROBLEM, POOL_TAG string
		READY, USED, PREPARING                        bool
	}
	if err := json.Unmarshal([]byte(out.String()), &rows); err != nil || len(rows) != 6 ||
		rows[0].POOL_TAG != "unassigned" || rows[0].PROBLEM == "" || !rows[1].READY ||
		rows[2].INSTANCE_ID != "i-3" || rows[2].READY || !rows[2].USED || !rows[2].PREPARING ||
		rows[2].ROLE != standbyRole || rows[2].ROLE_ID != "role-1" || !rows[3].READY ||
		rows[4].READY || rows[4].PROBLEM == "" || !rows[5].USED || rows[5].PROBLEM == "" {
		t.Fatalf("%v: %s", err, out.String())
	}
}

func TestStandbyReadiness(t *testing.T) {
	for _, bad := range []string{"bucket", "profile", "metadata", "stopped", "hold", "status", "image", "disk2/definition.env", "disk1/install", "disk2/nextboot", "boot/disk1", "prepare", "used", "denied"} {
		t.Run(bad, func(t *testing.T) {
			w := standbyWorld(t)
			standbyFixture(w, "i-1", "unassigned")
			i := w.Instances["i-1"]
			switch bad {
			case "bucket":
				i.Tags[bucketTag] = "other"
			case "profile":
				i.NoProfile = true
			case "metadata":
				i.NoMetaTags = true
			case "stopped":
				i.State = "stopped"
			case "hold":
				w.write("instances/i-1/hold", "hold emergency")
			case "image":
				w.write("instances/i-1/status", statusBody(stays, "disk0", "", "old"))
			case "used":
				w.write("used/i-1", "")
			case "denied":
				w.Fail = func(call string) (int, string) {
					if call == "s3:GetObject used/i-1" {
						return http.StatusForbidden, "AccessDenied"
					}
					return 0, ""
				}
			default:
				w.write(instanceFile("i-1", bad), "")
			}
			before := w.bucket()
			if err := standbyAssign(t.Context(), standbyCall(t, standbyRole, "i-1")); err == nil || !maps.Equal(before, w.bucket()) {
				t.Fatalf("assignment: %v", err)
			}
			if err := standbyReserve(t.Context(), standbyCall(t, "i-1", "unassigned/data")); err == nil || !maps.Equal(before, w.bucket()) {
				t.Fatalf("reservation: %v", err)
			}
		})
	}
}

func TestStandbyConcurrentClaims(t *testing.T) {
	w := standbyWorld(t)
	standbyFixture(w, "i-1", "unassigned")
	results := make(chan error, 2)
	for _, role := range []string{standbyRole, "other/app/client"} {
		c := standbyCall(t, role, "i-1")
		go func() { results <- standbyAssign(t.Context(), c) }()
	}
	if first, second := <-results, <-results; (first == nil) == (second == nil) {
		t.Fatalf("claims: %v, %v", first, second)
	}
	w.has("used/i-1", true)
	w.has("instances/i-1/prepare", true)
	w.has("instances/i-1/unassigned", false)
	if w.bucket()["instances/i-1/hold"] != "standby token" {
		t.Fatal("hold changed")
	}
}

func TestStandbyInterruptedClaim(t *testing.T) {
	for _, step := range []string{"lost acknowledgement", "competing claim", "emergency hold", "s3:DeleteObject instances/i-1/unassigned", "s3:PutObject instances/i-1/prepare", "s3:PutObject instances/i-1/assigned/" + standbyRole, "s3:GetObject instances/i-1/assigned/" + standbyRole} {
		t.Run(step, func(t *testing.T) {
			w := standbyWorld(t)
			standbyFixture(w, "i-1", "unassigned")
			w.Fail = func(call string) (int, string) {
				if call == step {
					return http.StatusForbidden, "AccessDenied"
				}
				if call == "s3:PutObject used/i-1" {
					switch step {
					case "lost acknowledgement":
						w.write("used/i-1", "")
						return http.StatusBadRequest, "RequestFailed"
					case "competing claim":
						w.write("used/i-1", "")
					case "emergency hold":
						w.write("instances/i-1/hold", "hold emergency")
					}
				}
				return 0, ""
			}
			if err := standbyAssign(t.Context(), standbyCall(t, standbyRole, "i-1")); err == nil {
				t.Fatal("unexpected success")
			}
			w.has("used/i-1", true)
			w.has("instances/i-1/hold", true)
			if step == "emergency hold" && w.bucket()["instances/i-1/hold"] != "hold emergency" {
				t.Fatal("emergency hold changed")
			}
			if !strings.HasPrefix(step, "s3:") {
				w.has("instances/i-1/unassigned", true)
			}
			w.Fail = nil
			before := w.bucket()
			if err := standbyAssign(t.Context(), standbyCall(t, standbyRole, "i-1")); err == nil || !maps.Equal(before, w.bucket()) {
				t.Fatalf("retry: %v", err)
			}
		})
	}
}
