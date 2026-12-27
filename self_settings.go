//go:build !stage1

package main

import (
	"context"
	"errors"
	"strings"
)

// diskBootSettings is the settings for one OS disk that section 9 prints. A broken definition can leave found empty.
type diskBootSettings struct {
	found  map[string]setting
	broken string // install mistakes, or why kernel options could not be read
}

// bootSettings is the per-disk outcome of reading S3 for one bootRequest (section 9).
type bootSettings struct {
	Disk1, Disk2 diskBootSettings
}

func lookupInstallDisk(ctx context.Context, s reader, id, group string, disk int) (diskBootSettings, error) {
	w, err := lookupKeysAt(ctx, s, instanceDiskDefinitionFile(id, disk), group)
	if err != nil {
		return diskBootSettings{}, err
	}
	d := diskBootSettings{found: w.found, broken: sanitizeSelfOutput(strings.Join(w.mistakes(), "; "))}
	if err := sortScripts(w.found); err != nil {
		// lookupKeysAt already included the invalid list in the disk's mistakes.
		d.found = nil
	}
	return d, nil
}

// kernelOptionsDisk reads only KERNEL_OPTIONS for a disk that is not being installed (section 5 and 9).
func kernelOptionsDisk(ctx context.Context, s reader, id, group string, disk int) (diskBootSettings, error) {
	found, err := diskSettings(ctx, s, id, group, disk)
	var wrong mistake
	if errors.As(err, &wrong) {
		return diskBootSettings{broken: sanitizeSelfOutput(string(wrong))}, nil
	}
	if err != nil {
		return diskBootSettings{}, err
	}
	opts := found["KERNEL_OPTIONS"]
	return diskBootSettings{found: map[string]setting{"KERNEL_OPTIONS": opts}}, nil
}

// Read install settings or just the kernel options for each requested disk.
// An invalid definition is reported on its disk. An S3 failure stops the read.
func bootSettingsForRequest(ctx context.Context, s reader, id, group string, req bootRequest) (bootSettings, error) {
	var out bootSettings
	if req.hold || req.problem != "" {
		return out, nil
	}
	for i, target := range []*diskBootSettings{&out.Disk1, &out.Disk2} {
		disk := i + 1
		name := []string{"disk1", "disk2"}[i]
		var err error
		switch {
		case disk == 1 && req.disk1Install || disk == 2 && req.disk2Install:
			*target, err = lookupInstallDisk(ctx, s, id, group, disk)
		case req.boot == name || req.nextboot == name:
			*target, err = kernelOptionsDisk(ctx, s, id, group, disk)
		}
		if err != nil {
			return bootSettings{}, err
		}
	}
	return out, nil
}
