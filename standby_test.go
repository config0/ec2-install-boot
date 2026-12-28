//go:build !stage1

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"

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
	w.write(instanceFile(id, "hold"), "standby token")
	w.write(instanceFile(id, "status"), statusBody(stays, "disk0", "", ""))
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
	w.write("instances/i-1/status", statusBody(stays, "disk0", "", ""))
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
