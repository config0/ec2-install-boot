//go:build !stage1

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type countingReader struct {
	inner fakeS3
	calls []string
}

func (c *countingReader) get(ctx context.Context, key string) ([]byte, bool, error) {
	c.calls = append(c.calls, key)
	return c.inner.get(ctx, key)
}

func TestBootSettingsHoldNoReads(t *testing.T) {
	store := fakeS3{"instances/i-1/disk1/definition.env": "STAGE2_IMAGE=x\n"}
	r := countingReader{inner: store}
	req := bootRequest{hold: true, disk1Install: true}
	got, err := bootSettingsForRequest(t.Context(), &r, "i-1", webRole, req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Disk1.found != nil || got.Disk2.found != nil || len(r.calls) != 0 {
		t.Fatalf("hold must not read settings: got %+v calls=%v", got, r.calls)
	}
}

func TestBootSettingsProblemNoReads(t *testing.T) {
	store := fakeS3{"instances/i-1/disk1/definition.env": "STAGE2_IMAGE=x\n"}
	r := countingReader{inner: store}
	req := bootRequestFromNames([]string{bootDisk1, "disk1/install"})
	if req.problem == "" {
		t.Fatal("want problem for E2")
	}
	got, err := bootSettingsForRequest(t.Context(), &r, "i-1", webRole, req)
	if err != nil || len(r.calls) != 0 {
		t.Fatalf("invalid request must not read: err=%v calls=%v", err, r.calls)
	}
	if got.Disk1.found != nil {
		t.Fatalf("got %+v", got)
	}
}

func TestBootSettingsWithoutRoleNoReads(t *testing.T) {
	r := countingReader{inner: fakeS3{ownDisk1: "STAGE2_IMAGE=disk:2", defaultFile: "KERNEL_OPTIONS=quiet"}}
	req := bootRequestFromNames([]string{bootDisk0, "disk1/install", "disk2/nextboot"})
	got, err := bootSettingsForRequest(t.Context(), &r, "i-1", "", req)
	if err != nil || got.Disk1.found != nil || got.Disk2.found != nil || len(r.calls) != 0 {
		t.Fatalf("without a role: got %+v, err=%v calls=%v", got, err, r.calls)
	}
}

func TestBootSettingsReadSets(t *testing.T) {
	const (
		id  = "i-1"
		def = "definitions/default/definition.env"
	)
	base := fakeS3{
		roleFile(webRole):                    "DEFINITION=default",
		def:                                  "STAGE1_IMAGE=def-1\nSTAGE2_IMAGE=def-2\nKERNEL_OPTIONS=from-def",
		"instances/i-1/disk1/definition.env": "STAGE2_IMAGE=d1-2\nKERNEL_OPTIONS=on-d1",
		"instances/i-1/disk2/definition.env": "KERNEL_OPTIONS=on-d2",
		"scripts/10-a.sh":                    "#",
	}
	ctx := t.Context()

	req := bootRequestFromNames([]string{bootDisk0, "disk1/install"})
	got, err := bootSettingsForRequest(ctx, base, id, webRole, req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Disk1.found["STAGE2_IMAGE"].value != "d1-2" || got.Disk1.found["STAGE1_IMAGE"].value != "def-1" {
		t.Fatalf("disk1 install lookup: %+v", got.Disk1.found)
	}
	if got.Disk2.found != nil {
		t.Fatalf("disk2 must not be read: %+v", got.Disk2)
	}

	req = bootRequestFromNames([]string{bootDisk2})
	got, err = bootSettingsForRequest(ctx, base, id, webRole, req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Disk2.found["KERNEL_OPTIONS"].value != "on-d2" {
		t.Fatalf("disk2 kernel only: %+v", got.Disk2)
	}
	if len(got.Disk2.found) != 1 {
		t.Fatalf("kernel-only disk2 should have KERNEL_OPTIONS only, got %+v", got.Disk2.found)
	}
	if got.Disk1.found != nil {
		t.Fatalf("disk1 must not be read: %+v", got.Disk1)
	}

	req = bootRequestFromNames([]string{bootDisk0, "disk1/install", "disk2/nextboot"})
	got, err = bootSettingsForRequest(ctx, base, id, webRole, req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Disk1.found == nil || got.Disk2.found == nil {
		t.Fatalf("install disk1 and nextboot disk2: %+v", got)
	}
	if got.Disk2.found["KERNEL_OPTIONS"].value != "on-d2" {
		t.Fatalf("nextboot disk2 kernel: %+v", got.Disk2)
	}
}

func TestBootSettingsBothInstallsOneBroken(t *testing.T) {
	const id = "i-1"
	store := fakeS3{
		roleFile(webRole):                    "DEFINITION=default",
		"definitions/default/definition.env": "STAGE1_IMAGE=one\nSTAGE2_IMAGE=two\n",
		"instances/i-1/disk1/definition.env": "TRANSITION=reboot",
		"instances/i-1/disk2/definition.env": "STAGE2_IMAGE=d2\n",
		"scripts/10-a.sh":                    "#",
	}
	req := bootRequestFromNames([]string{bootDisk0, "disk1/install", "disk2/install"})
	got, err := bootSettingsForRequest(t.Context(), store, id, webRole, req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Disk1.broken == "" || !strings.Contains(got.Disk1.broken, "TRANSITION") {
		t.Fatalf("disk1 broken: %q", got.Disk1.broken)
	}
	if got.Disk2.found["STAGE2_IMAGE"].value != "d2" {
		t.Fatalf("disk2 should still be checked: %+v broken=%q", got.Disk2.found, got.Disk2.broken)
	}
}

func TestBootSettingsScriptsSortedAndMissing(t *testing.T) {
	store := fakeS3{
		roleFile(webRole):                    "DEFINITION=default",
		"definitions/default/definition.env": "STAGE1_IMAGE=one\nSTAGE2_IMAGE=two\nSTAGE0_SCRIPTS=50-b.sh,10-a.sh\nSTAGE2_SCRIPTS=2.sh,1.sh",
		"scripts/10-a.sh":                    "#",
		"scripts/50-b.sh":                    "#",
		"scripts/1.sh":                       "#",
	}
	req := bootRequestFromNames([]string{bootDisk0, "disk1/install"})
	got, err := bootSettingsForRequest(t.Context(), store, "i-1", webRole, req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Disk1.found["STAGE0_SCRIPTS"].value != "10-a.sh,50-b.sh" {
		t.Fatalf("STAGE0_SCRIPTS order: %q", got.Disk1.found["STAGE0_SCRIPTS"].value)
	}
	if got.Disk1.found["STAGE2_SCRIPTS"].value != "1.sh,2.sh" {
		t.Fatalf("STAGE2_SCRIPTS order: %q", got.Disk1.found["STAGE2_SCRIPTS"].value)
	}
	if !strings.Contains(got.Disk1.broken, "2.sh does not exist") {
		t.Fatalf("missing script on disk1: %q", got.Disk1.broken)
	}
}

func TestBootSettingsKernelBrokenDoesNotBlockFields(t *testing.T) {
	store := fakeS3{
		roleFile(webRole):                    "DEFINITION=default",
		"instances/i-1/disk1/definition.env": "TRANSITION=reboot",
	}
	req := bootRequestFromNames([]string{bootDisk1})
	got, err := bootSettingsForRequest(t.Context(), store, "i-1", webRole, req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Disk1.broken == "" || !strings.Contains(got.Disk1.broken, "TRANSITION") {
		t.Fatalf("kernel-only broken: %q", got.Disk1.broken)
	}
	if got.Disk1.found != nil {
		t.Fatalf("broken kernel lookup should not set images: %+v", got.Disk1.found)
	}
}

func TestBootSettingsMissingImages(t *testing.T) {
	store := fakeS3{
		roleFile(webRole):                "DEFINITION=web",
		"definitions/web/definition.env": "STAGE2_IMAGE=web-2\n",
	}
	req := bootRequestFromNames([]string{bootDisk0, "disk1/install"})
	got, err := bootSettingsForRequest(t.Context(), store, "i-1", webRole, req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Disk1.broken, "STAGE1_IMAGE") {
		t.Fatalf("missing image: %q", got.Disk1.broken)
	}
}

func TestBootSettingsS3Failure(t *testing.T) {
	store := fakeS3{
		roleFile(webRole):                    "DEFINITION=default",
		"definitions/default/definition.env": "S3 IS DOWN",
	}
	req := bootRequestFromNames([]string{bootDisk0, "disk1/install"})
	_, err := bootSettingsForRequest(t.Context(), store, "i-1", webRole, req)
	if err == nil || errors.As(err, new(mistake)) {
		t.Fatalf("S3 down must propagate, not look like a bucket mistake: %v", err)
	}

	req = bootRequestFromNames([]string{bootDisk0, "disk1/install"})
	late := fakeS3{
		roleFile(webRole):                    "DEFINITION=default",
		"instances/i-1/disk1/definition.env": "DEFINITION=default",
		"definitions/default/definition.env": "STAGE1_IMAGE=one\nSTAGE2_IMAGE=two\nSTAGE2_SCRIPTS=x",
		"scripts/x":                          "S3 IS DOWN",
	}
	_, err = bootSettingsForRequest(t.Context(), late, "i-1", webRole, req)
	if err == nil || errors.As(err, new(mistake)) {
		t.Fatalf("script read failure: %v", err)
	}

	timeout := fakeS3{
		roleFile(webRole):                    "DEFINITION=default",
		"definitions/default/definition.env": "STAGE1_IMAGE=one\n",
	}
	timeoutReader := timeoutReader{inner: timeout}
	req = bootRequestFromNames([]string{bootDisk1})
	_, err = bootSettingsForRequest(t.Context(), &timeoutReader, "i-1", webRole, req)
	if err == nil || !unreachable(err) || !errors.As(retryable(err), new(unreachableError)) {
		t.Fatalf("retry rules: %v unreachable=%v", err, unreachable(err))
	}
}

type timeoutReader struct {
	inner fakeS3
}

func (t *timeoutReader) get(ctx context.Context, key string) ([]byte, bool, error) {
	if strings.HasPrefix(key, "instances/") && strings.Contains(key, "disk1/definition") {
		return nil, false, fmt.Errorf("read %s: %w", key, context.DeadlineExceeded)
	}
	return t.inner.get(ctx, key)
}

func TestBootSettingsInvalidScriptList(t *testing.T) {
	store := fakeS3{
		roleFile(webRole):                    "DEFINITION=default",
		"definitions/default/definition.env": "STAGE1_IMAGE=one\nSTAGE2_IMAGE=two",
		"instances/i-1/disk1/definition.env": "STAGE0_SCRIPTS=wrong name",
	}
	req := bootRequestFromNames([]string{bootDisk0, "disk1/install", "disk2/install"})
	got, err := bootSettingsForRequest(t.Context(), store, "i-1", webRole, req)
	if err != nil || !strings.Contains(got.Disk1.broken, "STAGE0_SCRIPTS") ||
		got.Disk2.broken != "" || got.Disk2.found["STAGE2_IMAGE"].value != "two" {
		t.Fatalf("malformed script list must affect disk 1 only: %+v err=%v", got, err)
	}
}

func TestBootSettingsInstallRejectsCLIFlagImages(t *testing.T) {
	const id = "i-1"
	def := "definitions/default/definition.env"
	disk1 := "instances/i-1/disk1/definition.env"
	disk2 := "instances/i-1/disk2/definition.env"

	cases := []struct {
		name      string
		badKey    string
		badDisk   int
		badValue  string
		otherDisk int
	}{
		{name: "disk2--help", badKey: "STAGE2_IMAGE", badDisk: 2, badValue: "--help", otherDisk: 1},
		{name: "disk2-h", badKey: "STAGE2_IMAGE", badDisk: 2, badValue: "-h", otherDisk: 1},
		{name: "disk1--help", badKey: "STAGE2_IMAGE", badDisk: 1, badValue: "--help", otherDisk: 2},
		{name: "disk2-stage1-h", badKey: "STAGE1_IMAGE", badDisk: 2, badValue: "-h", otherDisk: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := fakeS3{
				roleFile(webRole): "DEFINITION=default",
				def:               "STAGE1_IMAGE=registry.example/one:1\nSTAGE2_IMAGE=registry.example/two:1\n",
				disk1:             "KERNEL_OPTIONS=ok\n",
				disk2:             "KERNEL_OPTIONS=ok\n",
			}
			badFile := disk2
			if tc.badDisk == 1 {
				badFile = disk1
			}
			store[badFile] = tc.badKey + "=" + tc.badValue + "\n"
			req := bootRequestFromNames([]string{bootDisk0, "disk1/install", "disk2/install"})
			got, err := bootSettingsForRequest(t.Context(), store, id, webRole, req)
			if err != nil {
				t.Fatal(err)
			}
			ok := got.Disk1
			bad := got.Disk2
			if tc.otherDisk == 2 {
				ok, bad = got.Disk2, got.Disk1
			}
			if ok.broken != "" {
				t.Fatalf("valid disk must not be broken: %q", ok.broken)
			}
			if ok.found["STAGE1_IMAGE"].value != "registry.example/one:1" {
				t.Fatalf("valid disk images: %+v", ok.found)
			}
			wantFile := badFile
			if bad.broken == "" || !strings.Contains(bad.broken, wantFile) || !strings.Contains(bad.broken, tc.badKey) {
				t.Fatalf("bad disk broken=%q want file %q and key %q", bad.broken, wantFile, tc.badKey)
			}
			if bad.found != nil {
				t.Fatalf("bad disk must not export settings to the shell: %+v", bad.found)
			}
			body := formatTwoDiskSelfShow(req, got, "absent")
			if strings.Contains(body, tc.badValue+"\n") && strings.Contains(body, tc.badKey+"="+tc.badValue) {
				t.Fatalf("self show must not pass flag image to shell:\n%s", body)
			}
		})
	}
}

func TestBootSettingsBootReadsOnlyDefinitions(t *testing.T) {
	store := fakeS3{
		roleFile(webRole):                    "DEFINITION=default",
		"definitions/default/definition.env": "STAGE0_SCRIPTS=missing.sh\nKERNEL_OPTIONS=k",
	}
	r := countingReader{inner: store}
	req := bootRequestFromNames([]string{bootDisk1})
	got, err := bootSettingsForRequest(t.Context(), &r, "i-1", webRole, req)
	if err != nil || got.Disk1.broken != "" || got.Disk1.found["KERNEL_OPTIONS"].value != "k" {
		t.Fatalf("kernel options without scripts or images: %+v err=%v", got, err)
	}
	if strings.Join(r.calls, ",") != ownDisk1+","+roleFile(webRole)+","+defaultFile {
		t.Fatalf("unexpected S3 reads: %v", r.calls)
	}
}
