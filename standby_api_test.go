//go:build !stage1

package main

import (
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/config0/ec2-install-boot/test/fakeaws"
)

func TestStandbyAPIArguments(t *testing.T) {
	u := newUI(t)
	before := u.bucket()
	u.want(u.call("GET", "/api/standby/assign", ""), http.StatusMethodNotAllowed)
	u.want(u.call("POST", "/api/roles", "{}"), http.StatusMethodNotAllowed)
	for _, test := range []struct{ path, body string }{
		{"roles/create", `{"role":"data/db/server"}`},
		{"roles/set", `{"role":"data/db/server","definition":"data/db/other"}`},
		{"roles/create", `{"role":"data/db/server","definition":"web","yes":false}`},
		{"roles/delete", `{"role":"data/../server"}`},
		{"roles/delete", `{"role":"data/db/server","yes":false,"yes":true}`},
		{"standby/enroll", `{"id":"i-1","pool":""}`},
		{"standby/enroll", `{"id":"i-1","yes":null}`},
		{"standby/enroll", `{"id":"i-1","yes":true}`},
		{"standby/reserve", `{"id":"i-1","pool":"unassigned","yes":true}`},
		{"standby/assign", `{"role":"test/app/web","yes":true}`},
		{"roles/delete", `{"role":"test/app/web","confirmation":"wrong"}`},
		{"standby/enroll", `{"id":"i-1"} {}`},
		{"standby/reserve", `{"id":"i-1","pool":"unassigned/data//server"}`},
		{"standby/reserve", `{"id":"i-1","pool":"assigned/data/db/server"}`},
		{"standby/assign", `{"role":"Data/db/server"}`},
		{"standby/assign", `{"role":"data/db/server","id":""}`},
		{"standby/assign", `{"role":"data/db/server","id":"i-1/other"}`},
	} {
		u.want(u.call("POST", "/api/"+test.path, test.body), http.StatusBadRequest, `"error"`)
	}
	if !maps.Equal(before, u.bucket()) {
		t.Fatal("invalid requests changed the bucket")
	}
}

func TestStandbyAPIRole(t *testing.T) {
	u := newUI(t)
	u.write("definitions/web/definition.env", "STAGE1_IMAGE="+u.one+"\nSTAGE2_IMAGE="+u.two+"\n")
	u.want(u.call("POST", "/api/roles/create", `{"role":"data/db/server","definition":"web"}`), http.StatusOK, `"output"`)
	rows := u.jsonList("/api/roles")
	var found bool
	for _, row := range rows {
		if row["ROLE"] == "data/db/server" {
			id, _ := row["ROLE_ID"].(string)
			found = id != "" && row["DEFINITION"] == "web" && row["PROBLEM"] == ""
		}
	}
	if !found {
		t.Fatalf("missing or invalid role in %v", rows)
	}
	u.needsYes("/api/roles/delete", `{"role":"data/db/server"}`)
	u.write(roleFile("data/db/server"), "TRANSITION=kexec\n")
	u.badRequestNoSideEffects("POST", "/api/roles/set", `{"role":"data/db/server","definition":"web"}`, "missing DEFINITION")
}

func TestStandbyCLIArguments(t *testing.T) {
	w := newWorld(t)
	w.refused("role create data/db/server", "--definition")
	w.refused("standby assign data/db/server i-1", "wrong number")
	w.refused("standby assign data/db/server --id i-1 --id i-2", "only once")
	w.refused("standby enroll i-1 i-1", "wrong number")
	w.refused("standby reserve i-1 unassigned/Data", "not a valid pool path")
	w.refused("role delete data//server --yes", "not a valid role path")
	for _, key := range []string{
		"membership.lock", "teams/data/db/server/role-1.id", "teams/data/db/server/definition.env", "used/i-1",
		"instances/i-1/assigned/data/db/server", "instances/i-1/unassigned", "instances/i-1/unassigned/data",
		"instances/i-1/Assigned/data/db/server", "instances/i-1/prepare",
	} {
		w.refused("self delete "+key, "reserved key")
	}
}

func TestStandbyAPIConfirmation(t *testing.T) {
	const reserve = "/api/standby/reserve"
	const assign = "/api/standby/assign"
	const enroll = "/api/standby/enroll"
	preview := func(u ui, path, body string) string {
		u.t.Helper()
		before := u.bucket()
		r := u.want(u.call("POST", path, body), http.StatusConflict, `"need_yes":true`)
		token, _ := r.json()["confirmation"].(string)
		if token == "" || !maps.Equal(before, u.bucket()) {
			u.t.Fatalf("expected a read only preview with confirmation, got %s", r.body)
		}
		return strings.TrimSuffix(body, "}") + fmt.Sprintf(`,"yes":true,"confirmation":%q}`, token)
	}
	stale := func(u ui, path, approval string) {
		u.t.Helper()
		before := u.bucket()
		u.Calls()
		u.want(u.call("POST", path, approval), http.StatusPreconditionFailed)
		if !maps.Equal(before, u.bucket()) {
			u.t.Fatal("stale confirmation changed the bucket")
		}
		for _, call := range u.Calls() {
			if call != "s3:PutObject membership.lock" && call != "s3:DeleteObject membership.lock" {
				u.t.Fatalf("stale confirmation caused %s", call)
			}
		}
	}
	t.Run("reservation moved", func(t *testing.T) {
		u := newUI(t)
		standbyFixture(u.world, "i-2", "unassigned/test")
		approval := preview(u, reserve, `{"id":"i-2","pool":"unassigned/test/app"}`)
		u.ok("standby reserve i-2 unassigned/test/app/web --yes")
		stale(u, reserve, approval)
	})
	t.Run("role recreated", func(t *testing.T) {
		u := newUI(t)
		u.ok("role create data/db/server --definition default")
		standbyFixture(u.world, "i-2", "unassigned")
		approval := preview(u, assign, `{"role":"data/db/server","id":"i-2"}`)
		u.ok("role delete data/db/server --yes")
		u.ok("role create data/db/server --definition default")
		stale(u, assign, approval)
	})
	for _, path := range []string{reserve, enroll} {
		t.Run("role pool recreated"+path, func(t *testing.T) {
			u := newUI(t)
			u.ok("role create data/db/server --definition default")
			body := `{"id":"i-2"}`
			if path == reserve {
				standbyFixture(u.world, "i-2", "unassigned")
				body = `{"id":"i-2","pool":"unassigned/data/db/server"}`
			} else {
				u.Instances["i-2"] = fakeaws.New("")
				u.Instances["i-2"].Tags[poolTag] = "unassigned/data/db/server"
			}
			approval := preview(u, path, body)
			u.ok("role delete data/db/server --yes")
			u.ok("role create data/db/server --definition default")
			stale(u, path, approval)
			u.want(u.call("POST", path, preview(u, path, body)), http.StatusOK)
			u.has("instances/i-2/unassigned/data/db/server", true)
			u.has("instances/i-2/prepare", false)
			u.has("used/i-2", false)
		})
	}
	t.Run("launch placement changed", func(t *testing.T) {
		u := newUI(t)
		i := fakeaws.New("")
		u.Instances["i-2"] = i
		i.Tags[poolTag] = "unassigned"
		approval := preview(u, enroll, `{"id":"i-2"}`)
		i.Tags[poolTag] = "unassigned/test"
		stale(u, enroll, approval)
	})
	t.Run("enrollment reboots once", func(t *testing.T) {
		u := newUI(t)
		u.Instances["i-2"] = fakeaws.New("")
		u.Instances["i-2"].Tags[poolTag] = "unassigned"
		u.aged("instances/i-2/status", statusBody(stays, "disk0", "", ""), time.Minute)
		approval := preview(u, enroll, `{"id":"i-2"}`)
		u.Instances["i-2"].Tags[poolTag] = "unassigned/test"
		stale(u, enroll, approval)
		approval = preview(u, enroll, `{"id":"i-2"}`)
		u.rebooted("preview")
		u.Fail = func(call string) (int, string) {
			if call == "ec2:RebootInstances i-2" {
				return http.StatusForbidden, "UnauthorizedOperation"
			}
			return 0, ""
		}
		u.want(u.call("POST", enroll, approval), http.StatusBadGateway, "is enrolled as unassigned/test", "did not confirm the reboot")
		u.has("instances/i-2/unassigned/test", true)
		u.Fail = nil
		u.Calls()
		u.want(u.call("POST", enroll, approval), http.StatusOK, "already enrolled")
		u.rebooted("a second approval")
	})
	t.Run("automatic selection changed", func(t *testing.T) {
		u := newUI(t)
		standbyFixture(u.world, "i-2", "unassigned")
		approval := preview(u, assign, `{"role":"test/app/web"}`)
		standbyFixture(u.world, "i-3", "unassigned/test/app/web")
		stale(u, assign, approval)
	})
	t.Run("hold and definition changed", func(t *testing.T) {
		u := newUI(t)
		standbyFixture(u.world, "i-2", "unassigned")
		const body = `{"role":"test/app/web","id":"i-2"}`
		approval := preview(u, assign, body)
		u.aged("instances/i-2/hold", "standby fresh", time.Minute)
		stale(u, assign, approval)
		approval = preview(u, assign, body)
		u.webTemplate(u.bucket()[defaultFile])
		stale(u, assign, approval)
		approval = preview(u, assign, body)
		u.write(definitionFile("web"), u.bucket()[defaultFile]+"TRANSITION=kexec\n")
		stale(u, assign, approval)
	})
	t.Run("unchanged previews", func(t *testing.T) {
		u := newUI(t)
		u.Instances["i-2"] = fakeaws.New("")
		u.Instances["i-2"].Tags[poolTag] = "unassigned"
		approve := func(path, body string) {
			t.Helper()
			u.want(u.call("POST", path, preview(u, path, body)), http.StatusOK, "i-2")
		}
		approve(enroll, `{"id":"i-2"}`)
		u.aged("instances/i-2/status", statusBody(stays, "disk0", "", ""), -time.Second)
		approve(reserve, `{"id":"i-2","pool":"unassigned/test"}`)
		approve(assign, `{"role":"test/app/web"}`)
		u.has("instances/i-2/assigned/test/app/web", true)
		u.has("used/i-2", true)
	})
}

func TestStandbyAPIUnknownClaim(t *testing.T) {
	u := newUI(t)
	u.Instances["i-2"] = fakeaws.New("")
	u.Instances["i-2"].Tags[poolTag] = "unassigned"
	u.Instances["i-3"] = fakeaws.New("")
	u.Instances["i-3"].Tags[poolTag] = "unassigned"
	standbyFixture(u.world, "i-4", "unassigned")
	u.Fail = func(call string) (int, string) {
		if call == "s3:GetObject used/i-2" {
			return http.StatusForbidden, "AccessDenied"
		}
		return 0, ""
	}
	rows := u.jsonList("/api/standby")
	if len(rows) != 4 {
		t.Fatalf("standby rows: %v", rows)
	}
	if _, ok := rows[1]["USED"]; !ok {
		t.Fatal("unread claim omitted from response")
	}
	if rows[0]["USED"] != true || rows[0]["ENROLLABLE"] != false ||
		rows[1]["INSTANCE_ID"] != "i-2" || rows[1]["USED"] != nil || rows[1]["READY"] != false ||
		rows[1]["ENROLLABLE"] != false || !strings.Contains(strJSON(rows[1]["PROBLEM"]), "used/i-2") ||
		rows[2]["USED"] != false || rows[2]["ENROLLABLE"] != true || rows[2]["READY"] != false ||
		!strings.Contains(strJSON(rows[2]["PROBLEM"]), "missing membership") ||
		rows[3]["READY"] != true || rows[3]["ENROLLABLE"] != false {
		t.Fatalf("standby rows: %v", rows)
	}
	u.refused("standby enroll i-2 --yes", "used/i-2")
}
