//go:build !stage1

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

const envSelfBootInstallComplete = "EIB_SELF_BOOT_INSTALL_COMPLETE"

// installCompleteSelfBootOK is the fresh S3 read before the memory OS points boot/ after an install (section 7).
func installCompleteSelfBootOK(names []string, target string) error {
	req := bootRequestFromNames(names)
	if req.hold {
		return fmt.Errorf("install-complete self boot: hold is set")
	}
	if req.problem != "" {
		return fmt.Errorf("install-complete self boot: %s", req.problem)
	}
	if req.disk1Install || req.disk2Install {
		return fmt.Errorf("install-complete self boot: install is still set")
	}
	switch req.boot {
	case "disk0", target:
		return nil
	case "disk1", "disk2":
		return fmt.Errorf("install-complete self boot: boot/ already says %s, not %s", req.boot, target)
	default:
		return fmt.Errorf("install-complete self boot: boot/ is %q", req.boot)
	}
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

// guardedInstallCompleteSelfBootCheck lists the request folder, validates the install-complete state,
// compares the saved REQUEST_AT token, and returns whether the target boot marker is already present
// plus the boot/disk0 ETag when that object may be deleted conditionally.
func (t thisInstance) guardedInstallCompleteSelfBootCheck(ctx context.Context, disk, savedAt string) (targetWasPresent bool, disk0DeleteEtag string, err error) {
	entries, err := t.listRequestEntries(ctx)
	if err != nil {
		return false, "", fmt.Errorf("install-complete self boot: %w", err)
	}
	names := namesFromListing(t.id, entries)
	if err := installCompleteSelfBootOK(names, disk); err != nil {
		return false, "", err
	}
	if at := bootDisk0RequestAt(t.id, entries); at != savedAt {
		return false, "", fmt.Errorf("install-complete self boot: boot/disk0 request identity is %s, not %s", at, savedAt)
	}
	targetWasPresent = slices.Contains(names, "boot/"+disk)
	if e, ok := bootDisk0Entry(t.id, entries); ok {
		if e.etag == "" {
			return false, "", fmt.Errorf("install-complete self boot: boot/disk0 has no ETag")
		}
		disk0DeleteEtag = e.etag
	}
	return targetWasPresent, disk0DeleteEtag, nil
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
	guarded := os.Getenv(envSelfBootInstallComplete) != ""
	var targetWasPresent bool
	var disk0DeleteEtag string
	if guarded {
		savedAt := os.Getenv(envSelfBootInstallComplete)
		targetWasPresent, disk0DeleteEtag, err = t.guardedInstallCompleteSelfBootCheck(ctx, disk, savedAt)
		if err != nil {
			return err
		}
		if disk0DeleteEtag != "" {
			err := t.bucket.deleteIfMatch(ctx, prefix+"disk0", disk0DeleteEtag)
			var changed changedError
			if errors.As(err, &changed) {
				return fmt.Errorf("install-complete self boot: boot/disk0 changed during delete: %w", err)
			}
			if err != nil {
				return fmt.Errorf("could not clear %sdisk0 before setting %s: %w", prefix, want, err)
			}
		}
	} else {
		keys, err := t.bucket.list(ctx, prefix)
		if err != nil {
			return fmt.Errorf("list boot/: %w", err)
		}
		for _, entry := range keys {
			if entry.key == want {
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
