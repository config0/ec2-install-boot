//go:build !stage1

package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type standbyMachine struct {
	id  string
	ec2 instance
	membership
	hold, holdETag, markerETag              string
	claimRead, reported                     bool
	preparing, unregistered, awaitingStatus bool
}

func (s standbyMachine) ready() bool {
	return s.Problem == "" && validPool(s.Marker)
}

// Compare times from one S3 listing. A report from the launch can say stays
// before the memory OS has seen the standby hold.
func standbyReportAfterHold(id string, entries []entry, hold, report object) bool {
	h, _ := entryForKey(entries, instanceFile(id, "hold"))
	r, _ := entryForKey(entries, instanceFile(id, "status"))
	return report.found && !h.modified.IsZero() && r.modified.After(h.modified) &&
		h.etag == hold.etag && r.etag == report.etag
}

// Inspect the request underneath hold. A new launch may not have reported yet.
// Only the launch operator can attest to clean storage and retired access.
func cleanStandby(id string, names []string, statusFile object) string {
	var request []string
	for _, name := range names {
		switch name {
		case "hold":
		case "definition.env", "disk1/definition.env", "disk2/definition.env", "disk1/installed.json", "disk2/installed.json", "prepare":
			return instanceFile(id, name) + " is present"
		default:
			request = append(request, name)
		}
	}
	if state, errs, _ := classifyRequest(request); state != 2 {
		return fmt.Sprintf("%s needs a clean memory OS request, found %q %s", instanceFile(id, ""), request, strings.Join(errs, ", "))
	}
	if !statusFile.found {
		return ""
	}
	report := parseStatus(statusFile.data)
	if report.word != stays || report.boot != "disk0" || report.disk1 != "" || report.disk2 != "" {
		return instanceFile(id, "status") + " must report stays on disk0 with both OS images blank"
	}
	return ""
}

// Only the successful conditional writer may check the old reservation with
// its own claim present. Other readers see the interrupted claim as blocked.
func (a *account) inspectStandby(ctx context.Context, id string, roles roleCatalog, ownClaim bool) (standbyMachine, error) {
	s := standbyMachine{id: id}
	if !validID.MatchString(id) {
		s.Problem = fmt.Sprintf("invalid instance ID %q", id)
		return s, nil
	}
	known, err := a.instances(ctx, "instance-id", id)
	if err != nil {
		return s, err
	}
	i, ok := known[id]
	s.ec2 = i
	if !ok {
		s.ec2.state = "gone"
	}
	entries, err := a.listObjects(ctx, instanceFile(id, ""), true)
	if err != nil {
		return s, err
	}
	names := namesFromListing(id, entries)
	used, err := a.bucket.read(ctx, "used/"+id)
	if err != nil {
		return s, err
	}
	s.claimRead = true
	if ownClaim {
		if err := checkEmptyMarker("used/"+id, used); err != nil {
			return s, err
		}
		used = object{}
	}
	s.membership = classifyMembership(id, names, used, roles)
	s.preparing = stillPreparing(names)
	s.unregistered = !used.found && !slices.ContainsFunc(names, membershipName)
	if s.unregistered {
		s.Problem = "" // only the explicit enrollment command accepts this
	} else if s.Problem == "" {
		key := instanceFile(id, s.Marker)
		o, err := a.bucket.read(ctx, key)
		if err != nil {
			return s, err
		}
		if err := checkEmptyMarker(key, o); err != nil {
			s.Problem = err.Error()
		}
		s.markerETag = o.etag
	}
	if s.Problem != "" {
		return s, nil
	}
	if !ok {
		s.Problem = "EC2 does not know " + id + " in this region"
	} else if reason := a.blind(machine{id: id, instance: i, known: true}); reason != "" {
		s.Problem = reason
	} else if i.state != "running" && s.Role == "" {
		s.Problem = "EC2 must be running, found " + i.state
	}
	if s.Problem != "" {
		return s, nil
	}
	hold, err := a.bucket.read(ctx, instanceFile(id, "hold"))
	if err != nil {
		return s, err
	}
	s.hold, s.holdETag = string(hold.data), hold.etag
	if s.Role != "" {
		if slices.Contains(names, "prepare") {
			key := instanceFile(id, "prepare")
			o, err := a.bucket.read(ctx, key)
			if err != nil {
				return s, err
			}
			if err := checkEmptyMarker(key, o); err != nil {
				s.Problem = err.Error()
			}
		}
		return s, nil
	}
	if hold.found || !s.unregistered {
		if token, ok := strings.CutPrefix(s.hold, "standby "); !ok || strings.TrimSpace(token) == "" {
			s.Problem = instanceFile(id, "hold") + " needs an active standby hold. Never replace an emergency hold"
			return s, nil
		}
	}
	report, err := a.bucket.read(ctx, instanceFile(id, "status"))
	if err != nil {
		return s, err
	}
	s.reported = report.found
	s.Problem = cleanStandby(id, names, report)
	if s.Problem == "" && !s.unregistered && !standbyReportAfterHold(id, entries, hold, report) {
		s.awaitingStatus = true
		if report.found {
			s.Problem = instanceFile(id, "status") + " must be newer than the standby hold, waiting for the memory OS"
		} else {
			s.Problem = instanceFile(id, "status") + " is missing, waiting for the memory OS"
		}
	}
	return s, nil
}

func (a *account) standbyFleet(ctx context.Context, roles roleCatalog, forSelection bool) ([]standbyMachine, error) {
	known, err := a.instances(ctx, "tag-key", bucketTag)
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for id, i := range known {
		if i.bucket == a.name && i.live() {
			ids[id] = true
		}
	}
	for _, prefix := range []string{"instances/", "used/"} {
		entries, err := a.listObjects(ctx, prefix, true)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			id, _, _ := strings.Cut(strings.TrimPrefix(e.key, prefix), "/")
			if id != "" {
				ids[id] = true
			}
		}
	}
	var fleet []standbyMachine
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		s, err := a.inspectStandby(ctx, id, roles, false)
		if err != nil {
			if forSelection {
				return nil, err
			}
			s.Problem = err.Error()
		}
		if forSelection && s.unregistered && s.Problem == "" {
			s.Problem = "missing membership under " + instanceFile(id, "")
		}
		fleet = append(fleet, s)
	}
	return fleet, nil
}

func standbyList(ctx context.Context, c *call) error {
	roles, catalogErr := c.roleCatalog(ctx)
	fleet, err := c.standbyFleet(ctx, roles, false)
	if err != nil {
		return err
	}
	if catalogErr != nil && len(fleet) == 0 {
		return catalogErr
	}
	var rows []record
	for _, s := range fleet {
		var used any
		if s.claimRead {
			used = s.Used
		}
		enrollable := false
		problem := catalogErr
		if s.unregistered && s.Problem == "" {
			s.Problem = "missing membership under " + instanceFile(s.id, "")
			if problem == nil {
				_, role, err := s.enrollmentPlacement(roles)
				if err == nil && role != "" {
					_, err = c.assignmentDefinition(ctx, role)
				}
				enrollable = err == nil
				problem = err
			}
		}
		if problem != nil {
			if s.Problem != "" {
				s.Problem += ". "
			}
			s.Problem += problem.Error()
		}
		rows = append(rows, record{
			{"INSTANCE_ID", s.id}, {"NAME", s.ec2.name}, {"EC2_STATE", s.ec2.state},
			{"MEMBERSHIP", s.Marker}, {"ROLE", s.Role}, {"ROLE_ID", s.RoleID},
			{"POOL_TAG", s.ec2.pool}, {"ROLE_TAG", s.ec2.roleID}, {"PROBLEM", s.Problem},
			{"USED", used}, {"ENROLLABLE", enrollable}, {"READY", s.ready()}, {"PREPARING", s.preparing},
		})
	}
	return c.printTable(rows)
}

// The fleet is sorted by ID, so the first machine wins ties at each depth.
func (a *account) selectStandby(ctx context.Context, roles roleCatalog, role string) (string, error) {
	fleet, err := a.standbyFleet(ctx, roles, true)
	if err != nil {
		return "", err
	}
	best, id := 5, ""
	blocked := []string{"no ready standby for " + role}
	for _, s := range fleet {
		if s.Problem != "" {
			blocked = append(blocked, s.id+": "+s.Problem)
			continue
		}
		if rank := poolRank(s.Marker, role); rank > 0 && rank < best {
			best, id = rank, s.id
		}
	}
	if id == "" {
		return "", errors.New(strings.Join(blocked, "\n"))
	}
	return id, nil
}

func standbyEnroll(ctx context.Context, c *call) error {
	return c.changeStandby(ctx, c.args[0], "", "")
}

func standbyReserve(ctx context.Context, c *call) error {
	if !validPool(c.args[1]) {
		return fmt.Errorf("invalid pool %q", c.args[1])
	}
	return c.changeStandby(ctx, c.args[0], c.args[1], "")
}

func standbyAssign(ctx context.Context, c *call) error {
	role := c.args[0]
	if !validRolePath(role) {
		return fmt.Errorf("invalid role %q", role)
	}
	id := ""
	if len(c.args) > 1 {
		id = c.args[1]
		if !validID.MatchString(id) {
			return fmt.Errorf("invalid instance ID %q", id)
		}
	}
	return c.changeStandby(ctx, id, "", role)
}

func (s standbyMachine) enrollmentPlacement(roles roleCatalog) (pool, role string, err error) {
	if s.hold != "" {
		return "", "", refusal{msg: s.id + ": hold without membership, inspect the interrupted operation"}
	}
	return launchPlacement(s.ec2, roles)
}

func launchPlacement(i instance, roles roleCatalog) (pool, role string, err error) {
	if i.hasPool == i.hasRoleID {
		return "", "", fmt.Errorf("set exactly one of %s and %s", poolTag, roleIDTag)
	}
	if i.hasPool {
		return i.pool, "", roles.verifyPool(i.pool)
	}
	role, err = roles.resolve(i.roleID)
	return "", role, err
}

type assignmentSettings struct {
	name         string
	role, shared definition
}

func (b bucket) assignmentDefinition(ctx context.Context, role string) (assignmentSettings, error) {
	key := roleFile(role)
	f, found, err := readFile(ctx, b, key)
	if err != nil {
		return assignmentSettings{}, err
	}
	name := f.d["DEFINITION"]
	if !found || !validName.MatchString(name) {
		return assignmentSettings{}, fmt.Errorf("%s requires a shared DEFINITION", key)
	}
	shared, found, err := readFile(ctx, b, definitionFile(name))
	if err != nil {
		return assignmentSettings{}, err
	} else if !found {
		return assignmentSettings{}, fmt.Errorf("%s names missing %s", key, definitionFile(name))
	}
	return assignmentSettings{name, f.d, shared.d}, nil
}

// Both an assignment and an exact role pool name a role. Broader pools have no ID.
func (roles roleCatalog) targetRoleID(target string) string {
	_, scope, _ := strings.Cut(target, "/")
	return roles[scope]
}

// Bind the approval to the resolved move, including automatic selection and
// launch placement. The hold token stays in S3, never in the HTTP response.
func (a *account) standbyConfirmation(s standbyMachine, target, roleID string, def assignmentSettings) string {
	volumes := slices.Clone(s.ec2.volumes)
	slices.Sort(volumes)
	fields := []string{a.name, a.ec2.Options().Region, s.id, s.Marker, s.hold,
		target, roleID, def.name, def.role.String(), def.shared.String()}
	hash := sha256.New()
	fmt.Fprintf(hash, "%q", append(fields, volumes...))
	return fmt.Sprintf("%x", hash.Sum(nil))
}

// Only enrollment has neither an explicit pool nor an explicit role.
func (c *call) changeStandby(ctx context.Context, id, pool, role string) error {
	enroll := pool == "" && role == ""
	return c.withMembershipLock(ctx, func() error {
		roles, err := c.roleCatalog(ctx)
		if err != nil {
			return err
		}
		if role != "" && id == "" {
			if _, err := roles.verifyRole(role); err != nil {
				return err
			}
			id, err = c.selectStandby(ctx, roles, role)
			if err != nil {
				return err
			}
		}
		s, err := c.inspectStandby(ctx, id, roles, false)
		if err != nil {
			return err
		}
		if s.Problem != "" && !(enroll && s.awaitingStatus) {
			return refusal{msg: id + ": " + s.Problem}
		}
		if enroll {
			if !s.unregistered {
				c.say("%s already enrolled as %s", id, s.Marker)
				return nil
			}
			pool, role, err = s.enrollmentPlacement(roles)
			if err != nil {
				return err
			}
		} else if s.unregistered {
			return refusal{msg: "missing membership under " + instanceFile(id, "")}
		} else if !s.ready() {
			return refusal{msg: id + " already assigned to " + s.Role}
		}
		target := pool
		detail := ""
		var def assignmentSettings
		if role != "" {
			if _, err := roles.verifyRole(role); err != nil {
				return err
			}
			if !enroll && poolRank(s.Marker, role) == 0 {
				return refusal{msg: fmt.Sprintf("%s: %s is outside %s", id, role, s.Marker)}
			}
			def, err = c.assignmentDefinition(ctx, role)
			if err != nil {
				return err
			}
			target = "assigned/" + role
			detail = fmt.Sprintf(" (%s, DEFINITION=%s). The claim is permanent. A separate install will wipe the selected OS disk", roles[role], def.name)
		} else if err := roles.verifyPool(pool); err != nil {
			return err
		}
		roleID := roles.targetRoleID(target)
		confirmation := c.standbyConfirmation(s, target, roleID, def)
		if c.yes && c.confirmation != "" && c.confirmation != confirmation {
			return changedError("the standby preview for " + id)
		}
		if s.Marker == target {
			c.say("%s already reserved in %s", id, target)
			return nil
		}
		if !c.yes {
			source := s.Marker
			if enroll {
				source = "new launch"
			}
			confirm := "Confirm authority and clean storage and access for both scopes"
			if enroll {
				if s.reported {
					detail += ". The memory OS already reported before the standby hold, so EC2 reboots " + id + " once after the enrollment"
				} else {
					detail += ". If the memory OS reports before the standby hold is written, EC2 reboots " + id + " once after the enrollment"
				}
				confirm = "Confirm a new trusted launch with clean storage and access in the intended account, region and bucket"
			} else if role != "" {
				confirm += " for --id " + id
			}
			msg := fmt.Sprintf("%s in %s (%v): %s to %s%s. %s with --yes", id, c.account.name, s.ec2.volumes, source, target, detail, confirm)
			return refusal{yes: true, confirmation: confirmation, msg: msg}
		}
		if enroll && s.reported {
			if err := c.account.reboot(ctx, true, id); err != nil {
				return fmt.Errorf("nothing was enrolled: %w", err)
			}
		}
		result, err := c.commitStandby(ctx, s, target, roleID, def.name)
		if err != nil {
			return fmt.Errorf("%s: could not verify transition to %s. Inspect membership and hold before retrying: %w", id, target, err)
		}
		c.say("%s: %s%s. Hold retained", id, target, detail)
		if !enroll {
			return nil
		}
		// A first report can arrive while we verify the membership. Compare both times in one final listing.
		files, err := c.listObjects(ctx, instanceFile(id, ""), true)
		if err != nil {
			return fmt.Errorf("%s is enrolled, but could not check the first report before reboot: %w", id, err)
		}
		held, ok := entryForKey(files, instanceFile(id, "hold"))
		if !ok || held.etag != result.holdETag {
			return fmt.Errorf("%s is enrolled, but the hold changed. No reboot requested", id)
		}
		status, found := entryForKey(files, instanceFile(id, "status"))
		if !found || status.modified.After(held.modified) {
			return nil
		}
		if err := c.account.reboot(ctx, false, id); err != nil {
			return fmt.Errorf("%s is enrolled as %s under the standby hold, but EC2 did not confirm the reboot. Enrolling it again does not reboot it. Run aws ec2 reboot-instances --instance-ids %s\n%w",
				id, target, id, err)
		}
		c.say("%s: rebooted. Wait for the memory OS to report under the standby hold", id)
		return nil
	})
}

// commitStandby returns the machine as verified after the last write.
func (a *account) commitStandby(ctx context.Context, source standbyMachine, target, roleID, definitionName string) (standbyMachine, error) {
	id := source.id
	role, assign := strings.CutPrefix(target, "assigned/")
	if source.unregistered {
		token, err := a.writeHold(ctx, id, "standby", object{})
		if err != nil {
			return standbyMachine{}, err
		}
		if err := a.verifyWrittenHold(ctx, id, token); err != nil {
			return standbyMachine{}, err
		}
		source.hold = token
	}
	if assign {
		if err := a.put(ctx, "used/"+id, nil, &object{}); err != nil {
			return standbyMachine{}, fmt.Errorf("cannot confirm exclusive claim of used/%s: %w", id, err)
		}
	}
	roles, err := a.roleCatalog(ctx)
	if err != nil {
		return standbyMachine{}, err
	}
	if roles.targetRoleID(target) != roleID {
		return standbyMachine{}, fmt.Errorf("role ID changed for %s", target)
	}
	if assign {
		def, err := a.assignmentDefinition(ctx, role)
		if err != nil {
			return standbyMachine{}, err
		}
		if def.name != definitionName {
			return standbyMachine{}, fmt.Errorf("%s changed", roleFile(role))
		}
	} else if err := roles.verifyPool(target); err != nil {
		return standbyMachine{}, err
	}
	current, err := a.inspectStandby(ctx, id, roles, assign)
	if err != nil {
		return standbyMachine{}, err
	}
	if current.Problem != "" {
		return standbyMachine{}, errors.New(current.Problem)
	}
	if current.Marker != source.Marker || current.hold != source.hold || current.markerETag != source.markerETag {
		return standbyMachine{}, errors.New("membership or hold changed")
	}
	if source.unregistered {
		pool, role, err := launchPlacement(current.ec2, roles)
		if err != nil {
			return standbyMachine{}, err
		}
		if role != "" {
			pool = "assigned/" + role
		}
		if pool != target {
			return standbyMachine{}, errors.New("launch placement changed")
		}
	} else {
		if source.markerETag == "" {
			return standbyMachine{}, fmt.Errorf("missing ETag for %s", source.Marker)
		}
		if err := a.deleteIfMatch(ctx, instanceFile(id, source.Marker), source.markerETag); err != nil {
			return standbyMachine{}, err
		}
	}
	if assign {
		if err := a.put(ctx, instanceFile(id, "prepare"), nil, &object{}); err != nil {
			return standbyMachine{}, err
		}
	}
	if err := a.put(ctx, instanceFile(id, target), nil, &object{}); err != nil {
		return standbyMachine{}, err
	}
	roles, err = a.roleCatalog(ctx)
	if err != nil {
		return standbyMachine{}, err
	}
	result, err := a.inspectStandby(ctx, id, roles, false)
	if err != nil {
		return standbyMachine{}, err
	}
	if result.Problem != "" && !(source.unregistered && result.awaitingStatus) {
		return standbyMachine{}, errors.New(result.Problem)
	}
	if result.Marker != target || roles.targetRoleID(target) != roleID || result.preparing != assign || result.hold != source.hold {
		return standbyMachine{}, errors.New("membership, preparation or hold changed during verification")
	}
	return result, nil
}
