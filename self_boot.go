//go:build !stage1

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const envSelfBootInstallComplete = "EIB_SELF_BOOT_INSTALL_COMPLETE"

// The memory OS may select an OS only after all installs have finished. The first boot after
// assignment also needs the record of the install that the operator requested with nextboot.
func (r guestRequest) selfBootOK(disk string, installComplete bool) error {
	switch {
	case r.hold:
		return errors.New("hold is set")
	case r.problem != "":
		return errors.New(r.problem)
	case r.preparing && !(installComplete && r.installed[disk[len(disk)-1]-'1']):
		return errors.New("prepare permits only the boot of " + disk + " right after its install")
	case r.member.Role == "":
		return errors.New("no assigned role")
	case r.disk1Install || r.disk2Install:
		return errors.New("install is still set")
	}
	return nil
}

// readbackHasCompetingBoot reports another boot selection concurrent with guarded install-complete self boot.
func readbackHasCompetingBoot(keys []entry, prefix, target string) bool {
	for _, entry := range keys {
		rel, ok := strings.CutPrefix(entry.key, prefix)
		if !ok {
			continue
		}
		if rel == "disk0" {
			return true
		}
		if (rel == "disk1" || rel == "disk2") && rel != target {
			return true
		}
	}
	return false
}

// selfBoot removes every object under boot/ except the target and writes that marker (section 9).
// It does not change status, hold, install or nextboot.
func selfBoot(ctx context.Context, disk string) error {
	if disk != "disk1" && disk != "disk2" {
		return fmt.Errorf("self boot is disk1 or disk2, not %q", disk)
	}
	t, err := openThisInstance(ctx)
	if err != nil {
		return err
	}
	prefix := instanceFile(t.id, "boot/")
	want := prefix + disk
	savedAt := os.Getenv(envSelfBootInstallComplete)
	guarded := savedAt != ""
	action := "self boot"
	if guarded {
		action = "install-complete self boot"
	}
	entries, err := t.listRequestEntries(ctx)
	if err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	req, err := t.guestRequest(ctx, entries)
	if err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	if err := req.selfBootOK(disk, guarded); err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}

	targetWasPresent := req.boot == disk
	if guarded {
		if req.boot != "disk0" && !targetWasPresent {
			return fmt.Errorf("install-complete self boot: boot/ already says %s, not %s", req.boot, disk)
		}
		if req.requestAt != savedAt {
			return fmt.Errorf("install-complete self boot: boot/disk0 request identity is %s, not %s", req.requestAt, savedAt)
		}
		if e, ok := bootDisk0Entry(t.id, entries); ok {
			if e.etag == "" {
				return errors.New("install-complete self boot: boot/disk0 has no ETag")
			}
			err := t.bucket.deleteIfMatch(ctx, prefix+"disk0", e.etag)
			var changed changedError
			if errors.As(err, &changed) {
				return fmt.Errorf("install-complete self boot: boot/disk0 changed during delete: %w", err)
			}
			if err != nil {
				return fmt.Errorf("could not clear %sdisk0 before setting %s: %w", prefix, want, err)
			}
		}
	} else {
		for _, entry := range entries {
			if !strings.HasPrefix(entry.key, prefix) || entry.key == want {
				continue
			}
			if err := t.bucket.delete(ctx, entry.key); err != nil {
				return fmt.Errorf("could not clear %s before setting %s: %w", entry.key, want, err)
			}
		}
	}
	if err := t.bucket.put(ctx, want, nil, nil); err != nil {
		return fmt.Errorf("could not write %s: %w", want, err)
	}
	keys, err := t.bucket.list(ctx, prefix)
	if err != nil {
		return fmt.Errorf("wrote %s but could not list boot/ again: %w", want, err)
	}
	if len(keys) == 1 && keys[0].key == want {
		return nil
	}
	if guarded && readbackHasCompetingBoot(keys, prefix, disk) && !targetWasPresent {
		for _, entry := range keys {
			if entry.key == want {
				if err := t.bucket.delete(ctx, want); err != nil {
					return fmt.Errorf("wrote %s but could not undo after competing boot/: %w", want, err)
				}
				break
			}
		}
	}
	var got []string
	for _, entry := range keys {
		got = append(got, entry.key)
	}
	return fmt.Errorf("wrote %s but boot/ after readback contains [%s]", want, strings.Join(got, ", "))
}

func runSelfBoot(args []string, _ io.Writer) error {
	return onInstance(func(ctx context.Context) error { return selfBoot(ctx, args[0]) })
}
