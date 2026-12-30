//go:build !stage1

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func emptyDiskBlock(n int, install bool) string {
	prefix := fmt.Sprintf("DISK%d_", n)
	s := prefix + "INSTALL=" + yesNo(install) + "\n" + prefix + "BROKEN=\n"
	for _, key := range []string{"STAGE0_SCRIPTS", "STAGE2_SCRIPTS", "STAGE1_IMAGE", "STAGE2_IMAGE", "TRANSITION", "KERNEL_OPTIONS",
		"INSTALL_ID", "STAGE1_PULL", "STAGE2_PULL"} {
		s += prefix + key + "=\n"
	}
	return s
}

// wantBodyInstallSettingsReadRace is section 9 self show when install markers or boot/disk0 moved
// during a settings read. requestAt must come from bootDisk0RequestAt on a listing, not from output.
func wantBodyInstallSettingsReadRace(requestAt string) string {
	return "HOLD=no\n" +
		"BOOT=disk0\n" +
		"PROBLEM=the install request changed while settings were read\n" +
		"NEXTBOOT=\n" +
		emptyDiskBlock(1, false) +
		emptyDiskBlock(2, false) +
		"REQUEST_AT=" + requestAt + "\n"
}

func twoDiskSelfShowBody(t *testing.T, out string) string {
	t.Helper()
	const prefix = "INSTANCE_ID=i-1\nROLE_ID=role-web\n"
	if !strings.HasPrefix(out, prefix) {
		t.Fatalf("want INSTANCE_ID=i-1 header, got:\n%s", out)
	}
	return strings.TrimPrefix(out, prefix)
}

func TestFormatTwoDiskSelfShowHold(t *testing.T) {
	req := bootRequestFromNames([]string{"hold", bootDisk1, "disk1/install"})
	want := req.twoDiskHeader() + emptyDiskBlock(1, false) + emptyDiskBlock(2, false) + "REQUEST_AT=absent\n"
	if got := formatTwoDiskSelfShow(req, bootSettings{}, "absent"); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestFormatTwoDiskSelfShowInvalidRequest(t *testing.T) {
	req := bootRequestFromNames([]string{bootDisk1, "disk1/install"})
	if req.problem == "" {
		t.Fatal("want E2")
	}
	want := req.twoDiskHeader() + emptyDiskBlock(1, false) + emptyDiskBlock(2, false) + "REQUEST_AT=absent\n"
	if got := formatTwoDiskSelfShow(req, bootSettings{}, "absent"); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestTwoDiskSelfShowFullInstallAndNextbootDisk(t *testing.T) {
	const id = "i-1"
	store := fakeS3{
		roleFile(webRole):                    "DEFINITION=default",
		"definitions/default/definition.env": "STAGE1_IMAGE=def-1\nSTAGE2_IMAGE=def-2\nKERNEL_OPTIONS=from-def\n",
		"instances/i-1/disk1/definition.env": "STAGE2_IMAGE=d1-2\nKERNEL_OPTIONS=isolcpus=2-7 nohz_full=2-7\n",
		"instances/i-1/disk2/definition.env": "KERNEL_OPTIONS=on-d2\n",
		"instances/i-1/disk1/install":        testInstall("def-1", "d1:2"),
		"scripts/10-a.sh":                    "#",
	}
	digest := "@sha256:" + strings.Repeat("0", 64)
	req := bootRequestFromNames([]string{bootDisk0, "disk1/install", "disk2/nextboot"})
	set, err := bootSettingsForRequest(t.Context(), store, id, webRole, req)
	if err != nil {
		t.Fatal(err)
	}
	want := `HOLD=no
BOOT=disk0
PROBLEM=
NEXTBOOT=disk2
DISK1_INSTALL=yes
DISK1_BROKEN=
DISK1_STAGE0_SCRIPTS=
DISK1_STAGE2_SCRIPTS=
DISK1_STAGE1_IMAGE=def-1
DISK1_STAGE2_IMAGE=d1:2
DISK1_TRANSITION=switchroot
DISK1_KERNEL_OPTIONS=isolcpus=2-7 nohz_full=2-7
DISK1_INSTALL_ID=11111111-2222-4333-8444-555555555555
DISK1_STAGE1_PULL=def-1` + digest + `
DISK1_STAGE2_PULL=d1:2` + digest + `
DISK2_INSTALL=no
DISK2_BROKEN=
DISK2_STAGE0_SCRIPTS=
DISK2_STAGE2_SCRIPTS=
DISK2_STAGE1_IMAGE=
DISK2_STAGE2_IMAGE=
DISK2_TRANSITION=
DISK2_KERNEL_OPTIONS=on-d2
DISK2_INSTALL_ID=
DISK2_STAGE1_PULL=
DISK2_STAGE2_PULL=
REQUEST_AT=absent
`
	if got := formatTwoDiskSelfShow(req, set, "absent"); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestTwoDiskSelfShowMalformedScriptList(t *testing.T) {
	store := fakeS3{
		roleFile(webRole):                    "DEFINITION=default",
		"definitions/default/definition.env": "STAGE1_IMAGE=one\nSTAGE2_IMAGE=two",
		"instances/i-1/disk1/definition.env": "STAGE0_SCRIPTS=wrong name",
		"instances/i-1/disk1/install":        testInstall("one", "two"),
		"instances/i-1/disk2/install":        testInstall("one", "two"),
	}
	req := bootRequestFromNames([]string{bootDisk0, "disk1/install", "disk2/install"})
	set, err := bootSettingsForRequest(t.Context(), store, "i-1", webRole, req)
	if err != nil {
		t.Fatal(err)
	}
	body := formatTwoDiskSelfShow(req, set, "absent")
	if !strings.Contains(body, "DISK1_BROKEN=instances/i-1/disk1/definition.env: STAGE0_SCRIPTS") {
		t.Fatalf("disk1 broken: %s", body)
	}
	if !strings.Contains(body, "DISK2_STAGE2_IMAGE=two\n") {
		t.Fatalf("disk2 install ok: %s", body)
	}
	if !strings.Contains(body, "DISK2_BROKEN=\nDISK2_STAGE0_SCRIPTS=") {
		t.Fatalf("disk2 broken must be empty: %s", body)
	}
}

func TestTwoDiskSelfShowRequestAtFromListing(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk0", "")
	self, err := openThisInstance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	entries, err := self.listRequestEntries(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wantAt := bootDisk0RequestAt("i-1", entries)
	listed := 0
	w.Fail = func(call string) (int, string) {
		if call == "s3:ListBucket" {
			listed++
		}
		return 0, ""
	}
	var buf bytes.Buffer
	if err := self.twoDiskSelfShow(t.Context(), &buf); err != nil {
		t.Fatal(err)
	}
	if listed != 2 {
		t.Fatalf("want instance and role lists, got %d", listed)
	}
	if !strings.HasSuffix(buf.String(), "REQUEST_AT="+wantAt+"\n") {
		t.Fatalf("output:\n%s", buf.String())
	}
}

func TestTwoDiskSelfShowRequestAtAbsent(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk1", "")
	w.write(ownDisk1, "DEFINITION=default\n")
	self, err := openThisInstance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := self.twoDiskSelfShow(t.Context(), &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "REQUEST_AT=absent\n") {
		t.Fatalf("output:\n%s", buf.String())
	}
}

func TestTwoDiskSelfShowViaInstance(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk0", "")
	w.write("instances/i-1/disk1/install", "")
	w.write("instances/i-1/disk1/definition.env", "DEFINITION=default\nKERNEL_OPTIONS=a=b c d\n")
	self, err := openThisInstance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := self.twoDiskSelfShow(t.Context(), &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "DISK1_KERNEL_OPTIONS=a=b c d\n") {
		t.Fatalf("kernel options preserved: %s", buf.String())
	}
}

func TestTwoDiskSelfShowSettingsFailureNoPartial(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk0", "")
	w.write("instances/i-1/disk1/install", "")
	w.write(ownDisk1, "DEFINITION=default\n")
	self, err := openThisInstance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	w.Fail = func(call string) (int, string) {
		if call == "s3:GetObject definitions/default/definition.env" {
			return 403, "AccessDenied"
		}
		return 0, ""
	}
	var buf bytes.Buffer
	err = self.twoDiskSelfShow(t.Context(), &buf)
	if err == nil {
		t.Fatal("want error when definition read fails")
	}
	if buf.Len() != 0 {
		t.Fatalf("must not write partial output: %q", buf.Bytes())
	}
}

func TestTwoDiskSelfShowInstallRechecksMarkers(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk0", "")
	w.write("instances/i-1/disk1/install", "")
	w.write("instances/i-1/disk1/definition.env", "DEFINITION=default\n")
	self, err := openThisInstance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	listed := 0
	w.Fail = func(call string) (int, string) {
		if call == "s3:ListBucket" {
			listed++
		}
		return 0, ""
	}
	var buf bytes.Buffer
	if err := self.twoDiskSelfShow(t.Context(), &buf); err != nil {
		t.Fatal(err)
	}
	if listed != 4 {
		t.Fatalf("want two instance and role lists for an install request, got %d", listed)
	}
	if !strings.Contains(buf.String(), "DISK1_INSTALL=yes\n") {
		t.Fatalf("unchanged install should stay actionable:\n%s", buf.String())
	}
}

func TestTwoDiskSelfShowInstallHoldDuringSettingsRead(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk0", "")
	w.write("instances/i-1/disk1/install", "")
	w.write("instances/i-1/disk1/definition.env", "DEFINITION=default\nKERNEL_OPTIONS=old\n")
	self, err := openThisInstance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	listed := 0
	w.Fail = func(call string) (int, string) {
		if call == "s3:ListBucket" {
			listed++
			if listed == 3 {
				w.write("instances/i-1/hold", "")
			}
		}
		return 0, ""
	}
	var buf bytes.Buffer
	if err := self.twoDiskSelfShow(t.Context(), &buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "HOLD=yes\n") {
		t.Fatalf("hold must win over a pending install:\n%s", out)
	}
	if strings.Contains(out, "DISK1_INSTALL=yes\n") || strings.Contains(out, "KERNEL_OPTIONS=old\n") {
		t.Fatalf("must not mix hold with the old install settings:\n%s", out)
	}
}

func TestTwoDiskSelfShowInstallRollbackDuringDefinitionRead(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk0", "")
	w.write("instances/i-1/disk1/install", "")
	w.write("instances/i-1/disk1/definition.env", "DEFINITION=default\nKERNEL_OPTIONS=was-read\n")
	self, err := openThisInstance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	entries, err := self.listRequestEntries(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wantAt := bootDisk0RequestAt("i-1", entries)
	w.Fail = func(call string) (int, string) {
		if call == "s3:GetObject definitions/default/definition.env" {
			_ = os.Remove(filepath.Join(w.Dir, "instances/i-1/disk1/install"))
		}
		return 0, ""
	}
	var buf bytes.Buffer
	if err := self.twoDiskSelfShow(t.Context(), &buf); err != nil {
		t.Fatal(err)
	}
	body := twoDiskSelfShowBody(t, buf.String())
	if want := wantBodyInstallSettingsReadRace(wantAt); body != want {
		t.Fatalf("got body\n%s\nwant\n%s", body, want)
	}
}

func TestTwoDiskSelfShowInstallRaceBootDisk0BodyDuringDefinitionRead(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	when := time.Date(2026, 6, 15, 10, 30, 0, 0, time.UTC)
	bootKey := "instances/i-1/boot/disk0"
	w.write(bootKey, "")
	if err := os.Chtimes(filepath.Join(w.Dir, bootKey), when, when); err != nil {
		t.Fatal(err)
	}
	w.write("instances/i-1/disk1/install", "")
	w.write("instances/i-1/disk1/definition.env", "DEFINITION=default\nKERNEL_OPTIONS=still\n")
	self, err := openThisInstance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	entries, err := self.listRequestEntries(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	initialAt := bootDisk0RequestAt("i-1", entries)
	const replacedBody = "unique-boot-disk0-body-for-race\n"
	w.Fail = func(call string) (int, string) {
		if call == "s3:GetObject definitions/default/definition.env" {
			w.write(bootKey, replacedBody)
			if err := os.Chtimes(filepath.Join(w.Dir, bootKey), when, when); err != nil {
				w.t.Fatal(err)
			}
		}
		return 0, ""
	}
	var buf bytes.Buffer
	if err := self.twoDiskSelfShow(t.Context(), &buf); err != nil {
		t.Fatal(err)
	}
	entries, err = self.listRequestEntries(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wantAt := bootDisk0RequestAt("i-1", entries)
	if wantAt == initialAt || wantAt == "absent" {
		t.Fatalf("boot/disk0 identity must change: had %q now %q", initialAt, wantAt)
	}
	body := twoDiskSelfShowBody(t, buf.String())
	if want := wantBodyInstallSettingsReadRace(wantAt); body != want {
		t.Fatalf("got body\n%s\nwant\n%s", body, want)
	}
}

func TestTwoDiskSelfShowInstallRecheckListError(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	w.write("instances/i-1/boot/disk0", "")
	w.write("instances/i-1/disk1/install", "")
	w.write(ownDisk1, "DEFINITION=default\n")
	self, err := openThisInstance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	listed := 0
	w.Fail = func(call string) (int, string) {
		if call == "s3:ListBucket" {
			listed++
			if listed == 3 {
				return 403, "AccessDenied"
			}
		}
		return 0, ""
	}
	var buf bytes.Buffer
	err = self.twoDiskSelfShow(t.Context(), &buf)
	if err == nil {
		t.Fatal("want error on the second instance list")
	}
	if buf.Len() != 0 {
		t.Fatalf("must not write on recheck list failure: %q", buf.Bytes())
	}
}

func TestTwoDiskSelfShowListFailureNoPartial(t *testing.T) {
	w := newGuestWorld(t)
	withInstanceRole(t)
	self, err := openThisInstance(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	w.Fail = func(string) (int, string) { return 403, "AccessDenied" }
	var buf bytes.Buffer
	err = self.twoDiskSelfShow(t.Context(), &buf)
	if err == nil {
		t.Fatal("want list error")
	}
	if buf.Len() != 0 {
		t.Fatalf("must not write on list failure: %q", buf.Bytes())
	}
}
