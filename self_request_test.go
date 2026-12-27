package main

import (
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
)

func TestSelfRequestOutputSingleLine(t *testing.T) {
	r := bootRequestFromNames([]string{"boot/typo\nDISK1_INSTALL=yes\r\x00\x1b", "disk1/install"})
	got := formatTwoDiskSelfShow(r, bootSettings{}, "absent")
	if strings.Count(got, "\n") != 21 || strings.Contains(got, "\nDISK1_INSTALL=yes") || !strings.Contains(got, "\nDISK1_INSTALL=no\n") {
		t.Fatalf("a malformed S3 key changed the request fields: %q", got)
	}
}

func TestBootRequestFromNamesMalformedBootKey(t *testing.T) {
	key := "boot/disk1\n"
	r := bootRequestFromNames([]string{key})
	if r.disk1Install || r.disk2Install || r.nextboot != "" {
		t.Fatalf("invalid request must not install or nextboot: %+v", r)
	}
	if r.boot != "disk0" {
		t.Fatalf("boot=%q want disk0", r.boot)
	}
	if r.problem == "" {
		t.Fatal("want PROBLEM")
	}
	for _, ch := range r.problem {
		if unicode.IsControl(ch) {
			t.Fatalf("PROBLEM has control: %q", r.problem)
		}
	}
	if !strings.Contains(r.problem, "disk1") {
		t.Fatalf("problem=%q", r.problem)
	}
}

func TestBootRequestFromNamesInvalidMarkers(t *testing.T) {
	r := bootRequestFromNames([]string{bootDisk1, "disk1/install"})
	if r.hold || r.disk1Install || r.disk2Install {
		t.Fatalf("E2 must be safe: %+v", r)
	}
	if r.boot != "disk0" || r.problem == "" {
		t.Fatalf("got %+v", r)
	}

	r = bootRequestFromNames([]string{bootDisk0, "disk1/nextboot"})
	if r.disk1Install || r.nextboot != "" || r.problem == "" {
		t.Fatalf("nextboot without install: %+v", r)
	}

	r = bootRequestFromNames([]string{bootDisk0, "disk1/install", "disk1/nextboot", "disk2/nextboot"})
	if r.disk1Install || r.disk2Install || r.nextboot != "" || r.problem == "" {
		t.Fatalf("both nextboot markers: %+v", r)
	}
}

func TestBootRequestFromNamesBothInstallsNextboot(t *testing.T) {
	names := []string{bootDisk0, "disk1/install", "disk2/install", "disk1/nextboot"}
	r := bootRequestFromNames(names)
	if r != (bootRequest{boot: "disk0", nextboot: "disk1", disk1Install: true, disk2Install: true}) {
		t.Fatalf("got %+v", r)
	}
}

func TestBootRequestFromNamesHoldOverridesInvalid(t *testing.T) {
	names := []string{"hold", bootDisk1, "disk1/install"}
	r := bootRequestFromNames(names)
	if !r.hold {
		t.Fatal("want hold")
	}
	if r.disk1Install || r.disk2Install || r.nextboot != "" {
		t.Fatalf("hold must not allow installs: %+v", r)
	}
	if r.boot != "disk0" {
		t.Fatalf("boot=%q want disk0 on hold", r.boot)
	}
	if r.problem == "" {
		t.Fatal("hold still reports E1–E3")
	}
}

func TestBootRequestFromNamesDefaultBoot(t *testing.T) {
	r := bootRequestFromNames(nil)
	if r != (bootRequest{boot: "disk0"}) {
		t.Fatalf("got %+v", r)
	}
}

func TestBootRequestFromNamesIgnoresUnrelatedKeys(t *testing.T) {
	names := []string{"status", "disk1/definition.env", "stray-file", bootDisk2}
	r := bootRequestFromNames(names)
	if r.boot != "disk2" || r.problem != "" {
		t.Fatalf("got %+v", r)
	}
}

func TestBootDisk0RequestAt(t *testing.T) {
	const id = "i-1"
	when := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
	const tag = `"deadbeef"`
	entries := []entry{{key: instanceFile(id, bootDisk0), modified: when, etag: tag}}
	want := when.Format(time.RFC3339Nano) + " " + tag
	if got := bootDisk0RequestAt(id, entries); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if bootDisk0RequestAt(id, nil) != "absent" {
		t.Fatal("no entries")
	}
	if bootDisk0RequestAt(id, []entry{{key: instanceFile(id, "hold")}}) != "absent" {
		t.Fatal("no boot/disk0")
	}
	if bootDisk0RequestAt(id, []entry{{key: instanceFile(id, bootDisk0)}}) != "absent" {
		t.Fatal("zero time")
	}
	if bootDisk0RequestAt(id, []entry{{key: instanceFile(id, bootDisk0), modified: when}}) != "absent" {
		t.Fatal("missing ETag")
	}
}

func TestBootDisk0ListedWithoutIdentity(t *testing.T) {
	const id = "i-1"
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if bootDisk0ListedWithoutIdentity(id, nil) {
		t.Fatal("no listing")
	}
	if !bootDisk0ListedWithoutIdentity(id, []entry{{key: instanceFile(id, bootDisk0)}}) {
		t.Fatal("missing both")
	}
	if !bootDisk0ListedWithoutIdentity(id, []entry{{key: instanceFile(id, bootDisk0), modified: when}}) {
		t.Fatal("missing ETag")
	}
	if bootDisk0ListedWithoutIdentity(id, []entry{{key: instanceFile(id, bootDisk0), modified: when, etag: `"x"`}}) {
		t.Fatal("complete identity")
	}
}

func TestFailClosedAfterInstallChange(t *testing.T) {
	r := failClosedAfterInstallChange()
	if r.hold || r.disk1Install || r.disk2Install || r.nextboot != "" || r.boot != "disk0" || r.problem == "" {
		t.Fatalf("got %+v", r)
	}
}

func TestNamesFromListing(t *testing.T) {
	entries := []entry{
		{key: "instances/i-1/hold"},
		{key: "instances/i-1/boot/disk1"},
		{key: "instances/i-2/hold"},
	}
	got := namesFromListing("i-1", entries)
	want := []string{"hold", "boot/disk1"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}
