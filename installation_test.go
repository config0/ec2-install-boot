//go:build !stage1

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// identity reads a file that holds an installation, and fails when it is not a valid one.
func (w *world) identity(key string) installation {
	w.t.Helper()
	i, err := parseInstallation(key, []byte(w.bucket()[key]))
	if err != nil {
		w.t.Fatal(err)
	}
	return i
}

func TestParseInstallation(t *testing.T) {
	good := testInstall("docker.io/a/os:1-stage1", "docker.io/a/os:1")
	if i, err := parseInstallation("key", []byte(good)); err != nil || string(i.bytes()) != good {
		t.Fatalf("a valid identity: %+v, %v", i, err)
	}
	for name, body := range map[string]string{
		"empty":         " \n",
		"not JSON":      "yes",
		"two objects":   good + good,
		"unknown field": strings.Replace(good, "{", `{"verified_at":"now",`, 1),
		"no ID":         strings.Replace(good, "11111111-", "", 1),
		"no digest":     strings.Replace(good, "sha256:", "", 1),
		"a flag":        strings.Replace(good, "docker.io/a/os:1-stage1", "--help", 1),
	} {
		if _, err := parseInstallation("key", []byte(body)); err == nil || !strings.Contains(err.Error(), "key ") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestInstallIdentity(t *testing.T) {
	const install = "instances/i-1/disk1/install"
	w := newWorld(t)
	w.write("instances/i-1/status", statusBody(stays, "disk0", "", ""))

	w.ok("workflow deploy i-1 --disk 1 --yes --no-wait")
	first := w.identity(install)
	digest, err := lookup(t.Context(), w.two)
	if err != nil || first.Stage2Image != w.two || first.Stage2Digest != digest || first.Stage1Image != w.one {
		t.Fatalf("the request has %+v, want the pair %s %s with digest %s, %v", first, w.one, w.two, digest, err)
	}

	// Resume continues the same install. The definition, and the tag in the registry, do not count any more.
	w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=" + push(t, strings.Replace(w.two, "os:1", "other:1", 1)) + "\n")
	push(t, w.two)
	w.ok("workflow resume i-1 --yes --no-wait", w.two)
	if got := w.identity(install); got != first {
		t.Fatalf("resume changed the request from %+v to %+v", first, got)
	}

	// Each new request is a new install, also with the same images.
	w.write(defaultFile, "STAGE1_IMAGE="+w.one+"\nSTAGE2_IMAGE="+w.two+"\n")
	w.write(roleFile(webRole), "DEFINITION=default\n")
	w.ok("workflow deploy i-1 --disk 1 --yes --no-wait")
	second := w.identity(install)
	if second.ID == first.ID || second.Stage2Image != first.Stage2Image || second.Stage2Digest == first.Stage2Digest {
		t.Fatalf("a new request after the tag moved: %+v, before %+v", second, first)
	}
	w.ok("instance install i-1 --disk 1 --yes")
	if third := w.identity(install); third.ID == second.ID || third.Stage2Digest != second.Stage2Digest {
		t.Fatalf("instance install: %+v, before %+v", third, second)
	}

	// A completed record stays as it is when the shared definition changes.
	w.write("instances/i-1/disk1/installed.json", testInstall(w.one, w.two))
	w.webTemplate("STAGE1_IMAGE=" + w.one + "\nSTAGE2_IMAGE=docker.io/other/os:2\n")
	show := w.show("i-1")
	if show["DISK1_INSTALLED_ID"] != "11111111-2222-4333-8444-555555555555" || !strings.HasPrefix(strJSON(show["DISK1_INSTALLED_STAGE2"]), w.two+"@sha256:") {
		t.Errorf("the installed record: %v %v", show["DISK1_INSTALLED_ID"], show["DISK1_INSTALLED_STAGE2"])
	}

	// An install without an identity is refused by the operator commands and by the memory OS.
	w.write(install, "\n")
	w.refused("check", install+" is empty")
	w.refused("workflow resume i-1 --yes --no-wait", install+" is empty")
	withInstanceRole(t)
	w.ok("self show", "DISK1_BROKEN="+install+" is empty", "DISK1_STAGE2_PULL=\n")
}

func TestGuestInstallation(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/disk2/install", testInstall(w.one, w.two))
	id := w.identity("instances/i-1/disk2/install").ID
	record := filepath.Join(t.TempDir(), "installation.json")
	if err := os.WriteFile(record, []byte(w.ok("self installation disk2 "+id)), 0o644); err != nil {
		t.Fatal(err)
	}
	// Another request came in between.
	w.write("instances/i-1/disk2/install", strings.Replace(testInstall(w.one, w.two), "11111111", "22222222", 1))
	w.refused("self installation disk2 "+id, "now has installation 22222222-")
	w.refused("self installation disk0 "+id, "disk1 or disk2")
	// What is on the disk is still the first install, so that is what the record says.
	w.ok("self installed disk2 " + record)
	if got := w.identity("instances/i-1/disk2/installed.json").ID; got != id {
		t.Errorf("the record has %s, want %s", got, id)
	}
	w.has("instances/i-1/disk1/installed.json", false)
	w.ok("self delete instances/i-1/disk2/installed.json")
	w.has("instances/i-1/disk2/installed.json", false)
}

func TestInstanceVerify(t *testing.T) {
	old := workflowPollWait
	t.Cleanup(func() { workflowPollWait = old })
	workflowPollWait = func(context.Context, time.Duration) error { return nil }
	w := newWorld(t)
	const status, installed = "instances/i-1/status", "instances/i-1/disk1/installed.json"
	result := func(want string, more ...string) {
		t.Helper()
		var r map[string]any
		out, err := w.run("instance verify i-1 --json", nil)
		if start := strings.Index(out, "{"); start < 0 || json.Unmarshal([]byte(out[start:]), &r) != nil {
			t.Fatalf("no JSON: %s, %v", out, err)
		}
		if r["VERIFICATION"] != want || (err == nil) != (want == verified) {
			t.Errorf("got %v, %v, want %s", r, err, want)
		}
		for _, s := range more {
			if !strings.Contains(strJSON(r["REASON"]), s) {
				t.Errorf("the reason %q has no %q", r["REASON"], s)
			}
		}
	}
	sent := func(want int) {
		t.Helper()
		n := 0
		for _, call := range w.Calls() {
			if call == "ssm:SendCommand i-1" {
				n++
			} else {
				t.Errorf("verify did %s", call)
			}
		}
		if n != want {
			t.Errorf("%d commands were sent, want %d", n, want)
		}
	}
	record := testInstall(w.one, w.two)
	w.Instances["i-1"].Record = record
	w.Calls()

	w.aged("instances/i-1/boot/disk1", "", 3*time.Minute)
	w.aged(status, statusBody(runs, "disk0", w.two, ""), 4*time.Minute)
	result(unverified, "has not started")
	w.aged(status, statusBody(starts, "disk1", w.two, ""), 2*time.Minute)
	result(unverified, installed+" does not exist")
	w.Instances["i-1"].Ping = time.Now().Add(-150 * time.Second)
	w.aged(installed, record, 4*time.Minute)
	result(unverified, "has not started") // the handoff alone proves nothing
	sent(0)

	w.Instances["i-1"].Ping = time.Now()
	result(verified)
	sent(1)
	w.Instances["i-1"].Record = strings.Replace(record, "11111111", "22222222", 1)
	result(mismatched)
	w.Instances["i-1"].Record = strings.Replace(record, "sha256:", "sha256:f", 1)
	result(unverified, "not a valid installation")
	w.Instances["i-1"].Record = ""
	result(unverified, "No such file")
	w.Instances["i-1"].Record, w.Instances["i-1"].Silent = record, true
	result(unverified, "not answered yet")
	sent(4)

	w.Instances["i-1"].Silent = false
	for _, op := range []string{"DescribeInstanceInformation", "SendCommand", "GetCommandInvocation"} {
		w.Fail = func(call string) (int, string) {
			if strings.HasPrefix(call, "ssm:"+op) {
				return 403, "AccessDenied"
			}
			return 0, ""
		}
		result(unverified, op, "AccessDenied")
	}
	w.Fail = nil
	w.Calls()
	w.write(holdKey, "")
	result(unverified, "memory OS")
	w.show("i-1")
	w.ok("instance list")
	sent(0)
}
