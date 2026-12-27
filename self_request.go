package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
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

// diskBootSettings is the settings for one OS disk that section 9 prints. A broken definition can leave found empty.
type diskBootSettings struct {
	found  map[string]setting
	broken string // install mistakes, or why kernel options could not be read
}

// bootSettings is the per-disk outcome of reading S3 for one bootRequest (section 9).
type bootSettings struct {
	Disk1, Disk2 diskBootSettings
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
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

// listRequestEntries lists instances/<id>/ in S3 with no cache.
func (t thisInstance) listRequestEntries(ctx context.Context) ([]entry, error) {
	return t.bucket.list(ctx, instanceFile(t.id, ""))
}

// bootDisk0Entry is boot/disk0 in a listing, if it is there.
func bootDisk0Entry(id string, entries []entry) (e entry, ok bool) {
	key := instanceFile(id, bootDisk0)
	for _, ent := range entries {
		if ent.key == key {
			return ent, true
		}
	}
	return entry{}, false
}

// bootDisk0RequestAt is the identity of boot/disk0 from a listing: LastModified in UTC RFC3339Nano,
// a space, and the quoted ETag from LIST unchanged. It is absent when boot/disk0 is not listed,
// or when LastModified or ETag is missing.
func bootDisk0RequestAt(id string, entries []entry) string {
	e, ok := bootDisk0Entry(id, entries)
	if !ok || e.modified.IsZero() || e.etag == "" {
		return "absent"
	}
	return e.modified.UTC().Format(time.RFC3339Nano) + " " + e.etag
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

func (r bootRequest) twoDiskHeader() string {
	return "HOLD=" + yesNo(r.hold) + "\n" +
		"BOOT=" + r.boot + "\n" +
		"PROBLEM=" + r.problem + "\n" +
		"NEXTBOOT=" + r.nextboot + "\n"
}

// installRequestNeedsRecheck is true when self show will read install settings (section 9).
func installRequestNeedsRecheck(req bootRequest) bool {
	return !req.hold && req.problem == "" && (req.disk1Install || req.disk2Install)
}

// bootDisk0ListedWithoutIdentity is true when boot/disk0 is in the listing but has no REQUEST_AT token.
func bootDisk0ListedWithoutIdentity(id string, entries []entry) bool {
	e, ok := bootDisk0Entry(id, entries)
	return ok && (e.modified.IsZero() || e.etag == "")
}

// failClosedAfterInstallChange is emitted when the request markers moved during a settings read.
func failClosedAfterInstallChange() bootRequest {
	return bootRequest{
		boot:    "disk0",
		problem: sanitizeSelfOutput("the install request changed while settings were read"),
	}
}

func diskSelfShowLines(n int, install bool, d diskBootSettings) string {
	prefix := fmt.Sprintf("DISK%d_", n)
	s := prefix + "INSTALL=" + yesNo(install) + "\n" +
		prefix + "BROKEN=" + d.broken + "\n"
	for _, key := range keys[1:] { // DEFINITION is only for lookup
		s += prefix + key + "=" + d.found[key].value + "\n"
	}
	return s
}

// formatTwoDiskSelfShow is the section 9 self show output, without INSTANCE_ID. Tests and the boot
// scripts compare whole lines, so the order and keys stay fixed.
func formatTwoDiskSelfShow(req bootRequest, set bootSettings, requestAt string) string {
	return req.twoDiskHeader() +
		diskSelfShowLines(1, req.disk1Install, set.Disk1) +
		diskSelfShowLines(2, req.disk2Install, set.Disk2) +
		"REQUEST_AT=" + requestAt + "\n"
}

// twoDiskSelfShow collects the whole request before writing any lines to the boot script.
func (t thisInstance) twoDiskSelfShow(ctx context.Context, out io.Writer) error {
	entries, err := t.listRequestEntries(ctx)
	if err != nil {
		return err
	}
	names := namesFromListing(t.id, entries)
	req := bootRequestFromNames(names)
	requestAt := bootDisk0RequestAt(t.id, entries)
	if installRequestNeedsRecheck(req) && bootDisk0ListedWithoutIdentity(t.id, entries) {
		req = bootRequest{
			boot:    "disk0",
			problem: sanitizeSelfOutput("boot/disk0 has no LastModified or ETag"),
		}
		_, err = fmt.Fprintf(out, "INSTANCE_ID=%s\n%s", t.id, formatTwoDiskSelfShow(req, bootSettings{}, requestAt))
		return err
	}
	set, err := bootSettingsForRequest(ctx, t.bucket, t.id, t.group, req)
	if err != nil {
		return err
	}
	if installRequestNeedsRecheck(req) {
		entries, err = t.listRequestEntries(ctx)
		if err != nil {
			return err
		}
		names = namesFromListing(t.id, entries)
		after := bootRequestFromNames(names)
		afterAt := bootDisk0RequestAt(t.id, entries)
		if after != req || afterAt != requestAt {
			set = bootSettings{}
			switch {
			case after.hold:
				req = after
			default:
				req = failClosedAfterInstallChange()
			}
		}
		requestAt = afterAt
	}
	_, err = fmt.Fprintf(out, "INSTANCE_ID=%s\n%s", t.id, formatTwoDiskSelfShow(req, set, requestAt))
	return err
}
