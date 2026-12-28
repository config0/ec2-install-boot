//go:build !stage1

package main

import (
	"maps"
	"net/http"
	"testing"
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
