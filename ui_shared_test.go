//go:build !stage1

package main

import (
	"net/http"
	"testing"
)

// TestAPIDefinitionSetReportsAffectedInstance mirrors TestReportAfterDefinitionSet for the HTTP API.
func TestAPIDefinitionSetReportsAffectedInstance(t *testing.T) {
	u := newUI(t)
	u.write("definitions/web/definition.env", "STAGE1_IMAGE="+u.one+"\nSTAGE2_IMAGE="+u.two+"\n")
	u.write("instances/i-1/disk1/definition.env", "DEFINITION=web\n")
	u.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
	u.write("instances/i-1/boot/disk1", "")
	u.write("instances/i-1/boot/disk2", "")
	u.write("instances/i-1/hold", "")
	etag, _ := u.want(u.call("GET", "/api/definitions/web", ""), http.StatusOK).json()["ETAG"].(string)
	u.want(u.call("PUT", "/api/definitions/web", `{"keys":{"STAGE2_IMAGE":"`+u.two+`"}}`, "If-Match", etag), http.StatusOK, "warning:", "disk 1")
}

// TestAPIScriptPutReportsAffectedInstance mirrors TestReportAfterScriptSet for the HTTP API.
func TestAPIScriptPutReportsAffectedInstance(t *testing.T) {
	u := newUI(t)
	u.write(defaultFile, "STAGE1_IMAGE="+u.one+"\nSTAGE2_IMAGE="+u.two+"\nSTAGE2_SCRIPTS=need.sh\n")
	u.write("scripts/need.sh", "#!/bin/sh\n")
	u.write("instances/i-1/status", statusBody(runs, "disk0", "", ""))
	u.write("instances/i-1/boot/disk1", "")
	u.write("instances/i-1/hold", "")
	u.want(u.call("PUT", "/api/scripts/need.sh?yes=true", "#!/bin/sh\necho fix\n"), http.StatusOK, "written", "warning:", "disk 1")
}
