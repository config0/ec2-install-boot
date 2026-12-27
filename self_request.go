package main

import (
	"context"
	"slices"
	"strings"
	"unicode"
)

// bootRequest is what the memory OS and stage 1 read from the request files in S3 (section 9).
// It is built from a listing only. Settings and status are not read here.
type bootRequest struct {
	hold         bool
	boot         string // disk0, disk1, or disk2
	problem      string
	nextboot     string // disk1, disk2, or empty
	disk1Install bool
	disk2Install bool
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func (r bootRequest) String() string {
	return "HOLD=" + yesNo(r.hold) + "\n" +
		"BOOT=" + r.boot + "\n" +
		"PROBLEM=" + r.problem + "\n" +
		"NEXTBOOT=" + r.nextboot + "\n" +
		"DISK1_INSTALL=" + yesNo(r.disk1Install) + "\n" +
		"DISK2_INSTALL=" + yesNo(r.disk2Install) + "\n"
}

// sanitizeSelfOutput makes one line of self show safe for shell scripts.
func sanitizeSelfOutput(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

func namesFromListing(id string, entries []entry) []string {
	prefix := instanceFile(id, "")
	var names []string
	for _, e := range entries {
		name, ok := strings.CutPrefix(e.key, prefix)
		if !ok || name == "" {
			continue
		}
		names = append(names, name)
	}
	return names
}

// listRequestNames lists instances/<id>/ in S3 with no cache.
func (t thisInstance) listRequestNames(ctx context.Context) ([]string, error) {
	entries, err := t.bucket.list(ctx, instanceFile(t.id, ""))
	if err != nil {
		return nil, err
	}
	return namesFromListing(t.id, entries), nil
}

// Only pass actionable markers to the boot scripts for a valid unheld request.
func bootRequestFromNames(names []string) bootRequest {
	state, errs, _ := classifyRequest(names)
	r := bootRequest{hold: state == 1, boot: "disk0", problem: sanitizeSelfOutput(strings.Join(errs, "; "))}
	if r.hold || state == 0 {
		return r
	}
	switch state {
	case 3:
		r.boot = "disk1"
	case 4:
		r.boot = "disk2"
	}
	r.disk1Install = slices.Contains(names, "disk1/install")
	r.disk2Install = slices.Contains(names, "disk2/install")
	switch {
	case slices.Contains(names, "disk1/nextboot"):
		r.nextboot = "disk1"
	case slices.Contains(names, "disk2/nextboot"):
		r.nextboot = "disk2"
	}
	return r
}
