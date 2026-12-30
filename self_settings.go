//go:build !stage1

package main

import (
	"context"
	"errors"
	"strings"
)

func lookupInstallDisk(ctx context.Context, s reader, id, role string, disk int) (diskBootSettings, error) {
	w, install, err := lookupPendingInstall(ctx, s, id, role, disk)
	if err != nil {
		return diskBootSettings{}, err
	}
	d := diskBootSettings{found: w.found, install: install, broken: sanitizeSelfOutput(strings.Join(w.mistakes(), "; "))}
	if w.broken != "" || install.ID == "" {
		return diskBootSettings{broken: d.broken}, nil
	}
	if err := sortScripts(w.found); err != nil {
		// lookupKeysAt already included the invalid list in the disk's mistakes.
		d.found = nil
	}
	if w.invalidImage {
		d.found = nil
	}
	return d, nil
}

// kernelOptionsDisk reads only KERNEL_OPTIONS for a disk that is not being installed (section 5 and 9).
func kernelOptionsDisk(ctx context.Context, s reader, id, role string, disk int) (diskBootSettings, error) {
	found, err := diskSettings(ctx, s, id, role, disk)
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
func bootSettingsForRequest(ctx context.Context, s reader, id, role string, req bootRequest) (bootSettings, error) {
	var out bootSettings
	if req.hold || req.problem != "" || role == "" {
		return out, nil
	}
	for i, target := range []*diskBootSettings{&out.Disk1, &out.Disk2} {
		disk := i + 1
		name := []string{"disk1", "disk2"}[i]
		var err error
		switch {
		case disk == 1 && req.disk1Install || disk == 2 && req.disk2Install:
			*target, err = lookupInstallDisk(ctx, s, id, role, disk)
		case req.boot == name || req.nextboot == name:
			*target, err = kernelOptionsDisk(ctx, s, id, role, disk)
		}
		if err != nil {
			return bootSettings{}, err
		}
	}
	return out, nil
}
