//go:build !stage1

package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
)

// Only an intact assignment authorizes an ordinary operator action. Hold and
// repair deliberately do not call this check.
func assignmentProblem(m machine) string {
	if m.member.Problem != "" {
		return m.member.Problem
	}
	if m.member.Role == "" || m.member.RoleID == "" || !m.member.Used || m.member.Marker != "assigned/"+m.member.Role {
		return fmt.Sprintf("membership %q requires a verified role assignment", m.member.Marker)
	}
	return ""
}

func workflowMembershipProblem(m machine) string {
	if why := assignmentProblem(m); why != "" {
		return why
	}
	if filePresent(m.files, "prepare") {
		return "prepare requires instance install on one disk without --boot, then explicit instance boot after the memory OS stays"
	}
	return ""
}

func (a *account) checkAssignment(ctx context.Context, m machine) error {
	if why := assignmentProblem(m); why != "" {
		return refusal{msg: m.id + ": " + why}
	}
	if filePresent(m.files, "prepare") {
		key := instanceFile(m.id, "prepare")
		o, err := a.read(ctx, key)
		if err != nil {
			return err
		}
		return checkEmptyMarker(key, o)
	}
	return nil
}

// A second valid role is still a different owner. Never continue an earlier
// operator's request across a change of assignment or preparation.
func (a *account) recheckAssignment(ctx context.Context, before machine) (machine, error) {
	fresh := a.fresh()
	machines, err := fresh.look(ctx, []string{before.id})
	if err != nil {
		return machine{}, err
	}
	m := machines[0]
	if !m.known {
		return machine{}, fmt.Errorf("%s", unknownInstance(m.id))
	}
	if why := fresh.blind(m); why != "" {
		return machine{}, fmt.Errorf("%s: %s", m.id, why)
	}
	if err := fresh.checkAssignment(ctx, m); err != nil {
		return machine{}, err
	}
	if m.member != before.member || filePresent(m.files, "prepare") != filePresent(before.files, "prepare") ||
		!m.files["prepare"].Equal(before.files["prepare"]) {
		return machine{}, fmt.Errorf("%s: membership or prepare changed, so do not reboot", m.id)
	}
	return m, nil
}

func preparationProblem(m machine, req operatorRequest) string {
	if !filePresent(m.files, "prepare") {
		return ""
	}
	if req.nextboot != 0 || req.install == 3 {
		return "prepare permits only one install disk without --boot"
	}
	if req.boot == 0 {
		return ""
	}
	// Held reports can repeat image names from a previous boot. Require a
	// report newer than the disk 0 request made during this assignment.
	state, _, _ := classifyRequest(slices.Sorted(maps.Keys(m.files)))
	start, request := m.files["prepare"], m.files[bootDisk0]
	if state != 2 || start.IsZero() || request.Before(start) || !m.files["status"].After(request) ||
		m.status.word != stays || m.status.boot != "disk0" || !diskHasInstalledOS(m, req.boot) {
		return fmt.Sprintf("prepare needs a fresh stays report with an installed OS on disk %d and no hold, install or nextboot", req.boot)
	}
	return ""
}

// The first explicit OS selection ends preparation while disk 0 is still
// selected. If the delete fails, no OS boot request has been published.
func (a *account) finishPreparation(ctx context.Context, m machine) (machine, error) {
	key := instanceFile(m.id, "prepare")
	o, err := a.bucket.read(ctx, key)
	if err != nil {
		return machine{}, err
	}
	if err := checkEmptyMarker(key, o); err != nil {
		return machine{}, err
	}
	if o.etag == "" {
		return machine{}, fmt.Errorf("%s has no ETag", key)
	}
	if err := a.deleteIfMatch(ctx, key, o.etag); err != nil {
		return machine{}, err
	}
	delete(a.objects, key)
	m.files = maps.Clone(m.files)
	delete(m.files, "prepare")
	return a.recheckAssignment(ctx, m)
}
