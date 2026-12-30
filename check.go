//go:build !stage1

package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const e4NoStatusWarn = "status is missing or not valid, so the utility cannot tell which disks have an OS"

// Hold wins over the request, but a reservation still needs a clean state 2 underneath.
func membershipErrors(m machine) []string {
	if m.member.Problem != "" {
		return []string{m.member.Problem}
	}
	errs := present(m.prepareProblem)
	if validPool(m.member.Marker) {
		if !filePresent(m.files, "hold") {
			errs = append(errs, "standby requires hold")
		}
		for _, key := range []string{bootDisk1, bootDisk2, "disk1/install", "disk2/install", "disk1/nextboot", "disk2/nextboot",
			"disk1/definition.env", "disk2/definition.env", "disk1/installed.json", "disk2/installed.json", "prepare"} {
			if filePresent(m.files, key) {
				errs = append(errs, "standby must not have "+key)
			}
		}
		if m.status.disk1 != "" || m.status.disk2 != "" || m.status.word == starts {
			errs = append(errs, "standby status reports an installed OS")
		}
		return errs
	}
	if filePresent(m.files, "prepare") {
		if why := prepareRequestProblem(instanceFile(m.id, "prepare"), slices.Collect(maps.Keys(m.files))); why != "" {
			errs = append(errs, why)
		}
	}
	return errs
}

// evaluateOperator classifies the files of one machine (section 2) and reports E4–E6. It uses
// machine.files as the only source of request files. hold keeps state 1 even when errors are
// reported. Invalid unheld requests are never returned as a valid state.
func (a *account) evaluateOperator(ctx context.Context, m machine) (state int, errs, warns []string, err error) {
	names := slices.Sorted(maps.Keys(m.files))
	state, errs, warns = classifyRequest(names)
	errs = append(errs, membershipErrors(m)...)
	_, hold := m.files["hold"]
	statusOK := m.status.word != ""

	install := func(disk int) bool {
		_, ok := m.files[fmt.Sprintf("disk%d/install", disk)]
		return ok
	}
	diskHasOS := func(disk int) bool {
		switch disk {
		case 1:
			return m.status.disk1 != ""
		case 2:
			return m.status.disk2 != ""
		default:
			return false
		}
	}
	checkBootDisk := func(disk int, via string) {
		if disk == 0 || install(disk) {
			return
		}
		if statusOK {
			if !diskHasOS(disk) {
				errs = append(errs, fmt.Sprintf("%s asks for disk %d, which has no installed OS", via, disk))
			}
			return
		}
		if !slices.Contains(warns, e4NoStatusWarn) {
			warns = append(warns, e4NoStatusWarn)
		}
	}

	for _, name := range names {
		switch name {
		case bootDisk1:
			checkBootDisk(1, bootDisk1)
		case bootDisk2:
			checkBootDisk(2, bootDisk2)
		case "disk1/nextboot":
			checkBootDisk(1, "disk1/nextboot")
		case "disk2/nextboot":
			checkBootDisk(2, "disk2/nextboot")
		}
	}

	role := m.verifiedRole()
	for disk := 1; disk <= 2; disk++ {
		if !install(disk) || role == "" {
			continue
		}
		var ans answer
		if m.planned&(1<<(disk-1)) != 0 { // a preview: the identity is written with the request
			ans, err = a.lookupKeys(ctx, instanceDiskDefinitionFile(m.id, disk), role)
		} else {
			ans, _, err = lookupPendingInstall(ctx, a, m.id, role, disk)
		}
		if err != nil {
			return 0, nil, nil, err
		}
		errs = append(errs, ans.mistakes()...)
	}

	if m.known && !disk2Attached(m.instance) && disk2Requested(names) {
		errs = append(errs, "disk 2 is used but EC2 shows no volume at /dev/sdc or /dev/xvdc")
	}

	if len(errs) > 0 && !hold {
		state = 0
	}
	return state, errs, warns, nil
}

// reportAffectedLiveMachines re-reads the bucket and runs evaluateOperator once per live instance
// for which affected says true (section 3: definition set, script set, script delete).
func (c *call) reportAffectedLiveMachines(ctx context.Context, affected func(*account, machine) (bool, error)) error {
	fresh := c.fresh()
	machines, err := fresh.fleet(ctx)
	if err != nil {
		return fmt.Errorf("the change is already written, but the fleet could not be read back: %w", err)
	}
	var failed error
	for _, m := range machines {
		if !fresh.uses(m) || m.verifiedRole() == "" {
			continue
		}
		ok, err := affected(fresh, m)
		if err != nil {
			return fmt.Errorf("%s: the change is already written, but its users could not be checked: %w", m.label(), err)
		}
		if !ok {
			continue
		}
		if err := c.reportWrittenRequest(ctx, fresh, m); err != nil {
			failed = errors.Join(failed, err)
		}
	}
	return failed
}

// The operator has already changed S3. Hold keeps the machine safe even
// when the request under it is invalid, so report those errors as warnings.
func (c *call) reportWrittenRequest(ctx context.Context, fresh *account, m machine) error {
	state, errs, warns, err := fresh.evaluateOperator(ctx, m)
	if err != nil {
		return fmt.Errorf("%s: the change is already written, but the request could not be checked: %w. Run ec2-install-boot instance show %s", m.label(), err, m.id)
	}
	for _, w := range warns {
		c.say("%s: warning: %s", m.label(), w)
	}
	if state == 0 {
		return fmt.Errorf("%s: the change is already written, but the request matches no valid state: %s. Run ec2-install-boot instance show %s",
			m.label(), strings.Join(errs, "; "), m.id)
	}
	for _, e := range errs {
		c.say("%s: warning: %s", m.label(), e)
	}
	return nil
}

// Unlike a failed conditional write, the save succeeded before the conflict.
type replacedSettings string

func (key replacedSettings) Error() string {
	return "somebody else changed " + string(key) + " after the write"
}

// Read the selected disk's settings and the actual request from the same fresh account.
func (c *call) reportInstanceSettingsWrite(ctx context.Context, m machine, disk int, want string) error {
	fresh := c.fresh()
	failed := func(err error) error {
		return fmt.Errorf("%s: the change is already written, but disk %d settings or request could not be read back: %w. Run ec2-install-boot instance show %s", m.label(), disk, err, m.id)
	}
	entries, err := fresh.list(ctx, instanceFile(m.id, ""))
	if err != nil {
		return failed(err)
	}
	out, err := fresh.machineOfDisk(ctx, m.id, m.instance, m.known, folders(entries)[m.id], disk)
	if err != nil {
		return failed(err)
	}
	key := instanceDiskDefinitionFile(m.id, disk)
	data, found, err := fresh.get(ctx, key)
	if err != nil {
		return failed(err)
	}
	if !found || string(data) != want {
		return failed(replacedSettings(key))
	}
	for _, p := range append(fresh.problems(out), present(mixedPair(out.found))...) {
		c.say("%s: warning: %s", m.label(), p)
	}
	if err := c.reportWrittenRequest(ctx, fresh, out); err != nil {
		return err
	}
	c.say("%s: Next boot: %s", m.label(), operatorCurrentNextSentence(out))
	return nil
}

func (c *call) reportMachinesUsingDefinition(ctx context.Context, name string) error {
	return c.reportAffectedLiveMachines(ctx, func(a *account, m machine) (bool, error) {
		// The default is always read, even when a named definition supplies some keys.
		if name == "default" {
			return true, nil
		}
		return a.usesDefinition(ctx, m, name)
	})
}

func (c *call) reportMachinesUsingScript(ctx context.Context, script string) error {
	return c.reportAffectedLiveMachines(ctx, func(a *account, m machine) (bool, error) {
		return a.machineUsesScript(ctx, m, script)
	})
}

func disk2Requested(names []string) bool {
	return slices.Contains(names, bootDisk2) || slices.Contains(names, "disk2/install") || slices.Contains(names, "disk2/nextboot")
}

const unknownBucketObject = "nothing reads an object with this name. Delete it, or give it the right name"

func appendOperatorFindings(find func(level, object, problem string), object string, errs, warns []string) {
	for _, e := range errs {
		find("ERROR", object, e)
	}
	for _, w := range warns {
		find("WARNING", object, w)
	}
}

// finding is one line of check. An error keeps an instance from booting or installing as asked.
type finding struct {
	Level   string `json:"LEVEL"` // ERROR or WARNING
	Object  string `json:"OBJECT"`
	Problem string `json:"PROBLEM"`
}

// lateInstall is the age at which an install that is still there means a failure: stage 0 deletes it
// when it is done.
const lateInstall = 15 * time.Minute

// check reads everything and goes on after a mistake, so that one run shows them all.
func check(ctx context.Context, c *call) error {
	var all []finding
	seen := map[finding]bool{}
	find := func(level, object, problem string) {
		if f := (finding{level, object, problem}); problem != "" && !seen[f] {
			seen[f] = true
			all = append(all, f)
		}
	}

	entries, err := c.list(ctx, "")
	if err != nil {
		return err
	}
	for _, e := range entries {
		parts := strings.Split(e.key, "/")
		switch {
		case e.key == "membership.lock":
			continue
		case parts[0] == "used":
			if len(parts) != 2 || !validID.MatchString(parts[1]) {
				find("ERROR", e.key, "expected used/<instance-id>")
				continue
			}
			o, err := c.read(ctx, e.key)
			if err != nil {
				return err
			}
			if err := checkEmptyMarker(e.key, o); err != nil {
				find("ERROR", e.key, err.Error())
			}
		case parts[0] == "instances" && len(parts) >= 3 && validID.MatchString(parts[1]):
			continue // Check disk settings only after verifying the assignment.
		case recognizedDefinitionKey(e.key):
			if err := c.checkFile(ctx, e.key, find); err != nil {
				return err
			}
		case parts[0] == "teams": // roleCatalog validates paths, IDs and their uniqueness.
		case len(parts) == 2 && parts[0] == "scripts":
		default:
			find("WARNING", e.key, unknownBucketObject)
		}
	}

	// Check roles even if no instance uses them yet.
	h, err := c.hierarchy(ctx)
	if err != nil {
		find("ERROR", "teams/", err.Error())
	}
	for _, role := range slices.Sorted(maps.Keys(h.incomplete)) {
		find("ERROR", "role "+role, incompleteProblem(role, h.incomplete[role]))
	}
	roles := h.roles
	for _, role := range slices.Sorted(maps.Keys(roles)) {
		w, err := c.lookupKeys(ctx, roleFile(role), "")
		if err != nil {
			return err
		}
		c.checkAnswer(ctx, "role "+role, w, find)
	}

	// What an instance with only this definition would do.
	names, err := c.names(ctx, "definitions")
	if err != nil {
		return err
	}
	for _, name := range names {
		w, err := c.lookupKeys(ctx, definitionFile(name), "")
		if err != nil {
			return err
		}
		c.checkAnswer(ctx, "definition "+name, w, find)
	}

	machines, ec2Err := c.fleet(ctx)
	if ec2Err != nil {
		if !errors.Is(ec2Err, errDescribeInstances) {
			return ec2Err
		}
		// S3 still tells us which request files are present. Only EC2 can tell us a machine is gone.
		byID := folders(entries)
		for _, id := range slices.Sorted(maps.Keys(byID)) {
			if validID.MatchString(id) {
				m, err := c.machineOf(ctx, id, instance{}, false, byID[id])
				if err != nil {
					return err
				}
				machines = append(machines, m)
			}
		}
	}
	for _, m := range machines {
		object := "instance " + m.label()
		if ec2Err == nil && (!m.known || !m.live()) {
			if m.known && m.state == "shutting-down" {
				find("WARNING", object, "it is shutting down in EC2. Wait until it is terminated before deleting its folder")
			} else if !m.known {
				find("WARNING", object, "EC2 did not return the instance. Verify retirement before removing its folder")
			} else {
				find("WARNING", object, "it is terminated, and its folder is still there. ec2-install-boot instance forget "+m.id)
			}
			_, _, warns := classifyRequest(slices.Sorted(maps.Keys(m.files)))
			appendOperatorFindings(find, object, membershipErrors(m), warns)
			continue
		}
		if m.known {
			find("ERROR", object, c.blind(m))
		}
		_, opErrs, opWarns, err := c.evaluateOperator(ctx, m)
		if err != nil {
			return err
		}
		appendOperatorFindings(find, object, opErrs, opWarns)
		if !filePresent(m.files, "hold") {
			for disk := 1; disk <= 2; disk++ {
				key := fmt.Sprintf("disk%d/install", disk)
				if set, ok := m.files[key]; ok && m.state == "running" && time.Since(set) > lateInstall {
					last := "no valid status"
					if m.status.word != "" {
						last = m.status.word + " " + m.status.boot
					}
					find("WARNING", object, fmt.Sprintf("%s was set %s ago and is still there. Last status: %s. Run ec2-install-boot instance show %s",
						key, age(set), last, m.id))
				}
			}
		}
		role := m.verifiedRole()
		if role == "" {
			continue
		}
		for _, key := range []string{"disk1/definition.env", "disk2/definition.env"} {
			if filePresent(m.files, key) {
				if err := c.checkFile(ctx, instanceFile(m.id, key), find); err != nil {
					return err
				}
			}
		}
		c.checkAnswer(ctx, object, m.answer, find)
		if disk2Counts(m.instance, m.files) || disk2Requested(slices.Sorted(maps.Keys(m.files))) {
			w, err := c.lookupKeys(ctx, instanceDiskDefinitionFile(m.id, 2), role)
			if err != nil {
				return err
			}
			c.checkAnswer(ctx, object, w, find)
		}
	}

	if ec2Err != nil {
		find("WARNING", "EC2", "the instances are not checked: "+ec2Err.Error())
	}
	slices.SortStableFunc(all, func(a, b finding) int { return strings.Compare(a.Level, b.Level) })
	if c.json {
		var read any = len(machines)
		if ec2Err != nil {
			read = nil
		}
		if err := c.print(record{{"INSTANCES", read}, {"FINDINGS", append([]finding{}, all...)}}); err != nil {
			return err
		}
	} else {
		for _, f := range all {
			c.say("%s %s: %s", f.Level, f.Object, f.Problem)
		}
	}
	mistakes := 0
	for _, f := range all {
		if f.Level == "ERROR" {
			mistakes++
		}
	}
	if mistakes > 0 {
		return fmt.Errorf("%d errors in the bucket %s", mistakes, c.name)
	}
	if !c.json {
		c.say("no errors in %d definitions and %d instances", len(names), len(machines))
	}
	return nil
}

// checkFile checks the lines of one definition.env.
func (c *call) checkFile(ctx context.Context, key string, find func(level, object, problem string)) error {
	data, _, err := c.get(ctx, key)
	if err != nil {
		return err
	}
	_, err = parseDefinition(key, data, func(w string) { find("WARNING", key, strings.TrimPrefix(w, key+" ")) })
	if err != nil {
		find("ERROR", key, strings.TrimPrefix(strings.TrimPrefix(err.Error(), key), " "))
	}
	return nil
}

// checkAnswer checks what the lookup gives, and asks the registries for the images.
func (c *call) checkAnswer(ctx context.Context, object string, w answer, find func(level, object, problem string)) {
	for _, m := range slices.Concat(present(w.broken), w.noStage0) {
		find("ERROR", object, m)
	}
	for _, m := range w.noInstall {
		// Only "no image at all" is a warning: it fails an install, which nobody asked for yet.
		// A missing script, or one image without the other, is a mistake as on main.
		if strings.HasPrefix(m, "no STAGE1_IMAGE and no STAGE2_IMAGE") {
			find("WARNING", object, m)
		} else {
			find("ERROR", object, m)
		}
	}
	find("WARNING", object, mixedPair(w.found))
	for _, key := range []string{"STAGE1_IMAGE", "STAGE2_IMAGE"} {
		if s := w.found[key]; s.value != "" {
			v := c.judge(ctx, s.value)
			find("ERROR", s.from, v.missing)
			if v.unchecked != "" {
				find("WARNING", s.from, "not checked: "+v.unchecked)
			}
		}
	}
}
