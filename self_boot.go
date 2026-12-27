//go:build !stage1

package main

import (
	"context"
	"fmt"
	"io"
	"os"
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
	if req.nextboot != "" {
		return fmt.Errorf("install-complete self boot: nextboot is still set")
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
	if os.Getenv(envSelfBootInstallComplete) != "" {
		names, err := t.listRequestNames(ctx)
		if err != nil {
			return fmt.Errorf("install-complete self boot: %w", err)
		}
		if err := installCompleteSelfBootOK(names, disk); err != nil {
			return err
		}
	}
	prefix := instanceFile(t.id, "boot/")
	want := prefix + disk
	keys, err := t.bucket.list(ctx, prefix)
	if err != nil {
		return fmt.Errorf("list boot/: %w", err)
	}
	for _, entry := range keys {
		k := entry.key
		if k == want {
			continue
		}
		if err := t.bucket.delete(ctx, k); err != nil {
			return fmt.Errorf("could not clear %s before setting %s: %w", k, want, err)
		}
	}
	if err := t.bucket.put(ctx, want, nil, nil); err != nil {
		return fmt.Errorf("could not write %s: %w", want, err)
	}
	keys, err = t.bucket.list(ctx, prefix)
	if err != nil {
		return fmt.Errorf("wrote %s but could not list boot/ again: %w", want, err)
	}
	if len(keys) != 1 || keys[0].key != want {
		var got []string
		for _, entry := range keys {
			got = append(got, entry.key)
		}
		return fmt.Errorf("wrote %s but boot/ after readback contains [%s]", want, strings.Join(got, ", "))
	}
	return nil
}

func runSelfBoot(args []string, _ io.Writer) error {
	return onInstance(func(ctx context.Context) error { return selfBoot(ctx, args[0]) })
}
