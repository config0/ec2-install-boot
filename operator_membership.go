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

func (m machine) stillPreparing() bool {
	return stillPreparing(slices.Collect(maps.Keys(m.files)))
}

// Before its first install a machine has no request to continue.
func prepareIdleProblem(m machine) string {
	if m.stillPreparing() && !operatorInstallPending(m) {
		return "prepare waits for the first install. Use instance install or workflow deploy on one disk"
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

// The first request after a completed install ends preparation, and so does the
// first explicit OS selection. If the delete fails, no new request has been published.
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
