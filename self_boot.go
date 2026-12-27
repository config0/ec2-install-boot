//go:build !stage1

package main

import (
	"context"
	"fmt"
	"io"
	"strings"
)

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
