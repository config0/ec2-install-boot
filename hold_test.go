//go:build !stage1

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const holdKey = "instances/i-1/hold"

func TestHoldRefreshAtDelete(t *testing.T) {
	for _, command := range []string{
		"instance clear-hold i-1 --reboot",
		"instance boot i-1 --disk 0 --reboot",
		"instance install i-1 --disk 1 --reboot --yes",
		"workflow boot i-1 --disk 0 --no-wait",
		"instance forget i-1",
	} {
		t.Run(command, func(t *testing.T) {
			w := newWorld(t)
			if command == "instance forget i-1" {
				w.Instances["i-1"].State = "terminated"
			}
			w.write(holdKey, "")
			w.Fail = func(call string) (int, string) {
				if call == "s3:DeleteObject "+holdKey {
					w.write(holdKey, "hold newer")
				}
				return 0, ""
			}
			w.fails(command, "hold", "do not reboot")
			if got := w.bucket()[holdKey]; got != "hold newer" {
				t.Fatalf("expected the new hold to survive the delete, got %q", got)
			}
			w.rebooted(command)
		})
	}
}

func TestHoldLostAtDelete(t *testing.T) {
	w := newWorld(t)
	w.write(holdKey, "hold original")
	w.Fail = func(call string) (int, string) {
		if call == "s3:DeleteObject "+holdKey {
			if err := os.Remove(filepath.Join(w.Dir, holdKey)); err != nil {
				t.Error(err)
			}
		}
		return 0, ""
	}
	w.fails("instance boot i-1 --disk 0 --reboot", "hold", "do not reboot")
	w.rebooted("lost hold")
}

func TestHoldFreshToken(t *testing.T) {
	w := newWorld(t)
	seen := map[string]bool{}
	for _, command := range []string{"instance hold i-1", "instance hold i-1", "workflow repair i-1 --no-wait"} {
		w.ok(command)
		body := w.bucket()[holdKey]
		if !strings.HasPrefix(body, "hold ") || body == "hold " || seen[body] {
			t.Fatalf("%s did not write a fresh hold token", command)
		}
		seen[body] = true
	}
}

func TestConcurrentHoldWrite(t *testing.T) {
	for _, command := range []string{"instance hold i-1 --reboot", "workflow repair i-1 --no-wait"} {
		for _, existing := range []bool{false, true} {
			t.Run(command, func(t *testing.T) {
				w := newWorld(t)
				if existing {
					w.write(holdKey, "")
				}
				w.Fail = func(call string) (int, string) {
					if call == "s3:PutObject "+holdKey {
						w.write(holdKey, "hold newer")
					}
					return 0, ""
				}
				w.fails(command, "hold")
				if got := w.bucket()[holdKey]; got != "hold newer" {
					t.Fatalf("overwrote concurrent hold with %q", got)
				}
				w.rebooted(command)
			})
		}
	}
}

func TestHoldChangedBeforeReboot(t *testing.T) {
	for _, tc := range []struct{ command, at string }{
		{"instance hold i-1 --reboot", "ec2:RebootInstances(dry run) i-1"},
		{"instance reboot i-1 --yes", "ec2:RebootInstances(dry run) i-1"},
		{"workflow repair i-1 --no-wait", "s3:GetObject " + defaultFile},
		{"instance clear-hold i-1 --reboot", "ec2:RebootInstances(dry run) i-1"},
		{"workflow boot i-1 --disk 0 --no-wait", "ec2:RebootInstances(dry run) i-1"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			w := newWorld(t)
			w.write(holdKey, "hold original")
			w.Fail = func(call string) (int, string) {
				if call == tc.at {
					w.write(holdKey, "hold newer")
				}
				return 0, ""
			}
			w.fails(tc.command, "hold", "do not reboot")
			if got := w.bucket()[holdKey]; got != "hold newer" {
				t.Fatalf("expected the new hold, got %q", got)
			}
			w.rebooted(tc.command)
		})
	}
}

func TestHoldAddedAfterRequestReadback(t *testing.T) {
	w := newWorld(t)
	w.Fail = func(call string) (int, string) {
		if call == "s3:GetObject instances/i-1/boot/disk0" {
			if _, written := w.bucket()["instances/i-1/boot/disk0"]; written {
				w.write(holdKey, "hold newer")
			}
		}
		return 0, ""
	}
	w.fails("instance install i-1 --disk 1 --reboot --yes", "hold", "do not reboot")
	if got := w.bucket()[holdKey]; got != "hold newer" {
		t.Fatalf("expected the new hold, got %q", got)
	}
	w.rebooted("hold added after readback")
}

func TestSupersededRequestStaysHeld(t *testing.T) {
	w := newWorld(t)
	w.write(holdKey, "hold original")
	w.Fail = func(call string) (int, string) {
		if call == "s3:PutObject instances/i-1/disk1/install" {
			w.write("instances/i-1/boot/disk0", "different request")
		}
		return 0, ""
	}
	w.fails("instance install i-1 --disk 1 --reboot --yes", "boot/disk0 changed", "do not reboot")
	if got := w.bucket()[holdKey]; got != "hold original" {
		t.Fatalf("released a superseded request, got hold %q", got)
	}
	w.rebooted("superseded request")
}
