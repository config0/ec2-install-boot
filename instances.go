//go:build !stage1

package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"
)

// fleet reads all instances of this bucket: those whose tag names it, and those with a folder in it.
func (a *account) fleet(ctx context.Context) ([]machine, error) {
	return a.readFleet(ctx, false)
}

func (a *account) readFleet(ctx context.Context, keepBlocked bool) ([]machine, error) {
	known, err := a.instances(ctx, "tag-key", bucketTag)
	if err != nil {
		return nil, err
	}
	entries, err := a.list(ctx, "instances/")
	if err != nil {
		return nil, err
	}
	byID := folders(entries)
	var untagged []string
	for id := range byID {
		if _, ok := known[id]; !ok && validID.MatchString(id) {
			untagged = append(untagged, id)
		}
	}
	more, err := a.instances(ctx, "instance-id", untagged...)
	if err != nil {
		return nil, err
	}
	maps.Copy(known, more)
	for id, i := range known {
		if i.bucket == a.name && i.live() && byID[id] == nil {
			byID[id] = nil // Include unregistered instances.
		}
	}
	// ponytail: one read after the other. A fleet of hundreds would want a few at a time.
	var machines []machine
	for _, id := range slices.Sorted(maps.Keys(byID)) {
		if !validID.MatchString(id) {
			continue // check names it
		}
		i, ok := known[id]
		m, err := a.machineOf(ctx, id, i, ok, byID[id])
		if err == nil && keepBlocked {
			// Read the other disk's file before evaluating the request, while we
			// can still distinguish its read error from a shared definition error.
			_, err = a.definitionOnDisk(ctx, m, 2)
		}
		if err != nil {
			if !keepBlocked || !errors.As(err, new(instanceReadError)) || ctx.Err() != nil {
				return nil, err
			}
			problem := fmt.Sprintf("%s is blocked. Retry the read. %v", id, err)
			m.member.Problem = strings.Join(present(m.member.Problem, problem), "; ")
			m.answer = answer{}
		}
		machines = append(machines, m)
	}
	return machines, nil
}

// uses says if the instance can boot again and reads its definition from this bucket.
func (a *account) uses(m machine) bool {
	return m.known && m.live() && (m.instance.bucket == a.name || m.instance.bucket == "")
}

func instanceList(ctx context.Context, c *call) error {
	if c.definition != "" {
		if _, found, err := c.get(ctx, definitionFile(c.definition)); err != nil {
			return err
		} else if !found {
			return fmt.Errorf("%s does not exist", definitionFile(c.definition))
		}
	}
	// A filtered list or a stream of IDs cannot represent an unknown match.
	machines, err := c.readFleet(ctx, !c.ids && c.definition == "")
	if err != nil {
		return err
	}
	var pings map[string]ping
	if !c.ids {
		if pings, err = c.pings(ctx, ""); err != nil {
			log.Printf("SSM is not read, which needs the right ssm:DescribeInstanceInformation: %v", err)
		}
	}
	var rows []record
	var ids []string
	for _, m := range machines {
		if (c.definition != "" || c.ids) && !c.uses(m) {
			continue
		}
		if c.definition != "" {
			d1, d2, err := c.definitionsOnDisks(ctx, m)
			if err != nil {
				return err
			}
			names, err := c.definitionNames(ctx, m, d1, d2)
			if err != nil {
				return err
			}
			if !slices.Contains(names, c.definition) {
				if d1.unknown || d2.unknown {
					log.Printf("%s is left out, because its definition is not known: %s", m.id, m.broken)
				}
				continue
			}
		}
		if c.ids {
			if m.state == "running" {
				ids = append(ids, m.id)
			}
			continue
		}
		state := m.state
		if !m.known {
			state = "gone"
		}
		op, err := c.operatorView(ctx, m)
		if err != nil {
			return err
		}
		row := record{{"INSTANCE_ID", m.id}, {"NAME", m.name}, {"EC2_STATE", state}}
		row = append(row, op.definitionOutputFields(false)...)
		row = append(row, op.operatorFields(false)...)
		row = append(row, ssmFields(pings, m.id)...)
		row = append(row, field{"ERRORS", op.errs}, field{"WARNINGS", op.warns})
		rows = append(rows, row)
	}
	if c.ids {
		for _, id := range ids {
			c.say("%s", id)
		}
		return nil
	}
	return c.printTable(rows)
}

func orNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func ssmFields(pings map[string]ping, id string) record {
	if pings == nil {
		return record{{"SSM", nil}, {"SSM_LAST_PING", nil}}
	}
	p, ok := pings[id]
	if !ok {
		return record{{"SSM", "not registered"}, {"SSM_LAST_PING", nil}}
	}
	var last any
	if !p.last.IsZero() {
		last = p.last
	}
	return record{{"SSM", p.displayStatus(time.Now())}, {"SSM_LAST_PING", last}}
}

// fields includes the source of each setting and the order in which scripts run.
// An absent disk or a broken definition has no known settings.
func (w answer) fields(prefix string) record {
	var r record
	for _, key := range keys[1:] {
		name := prefix + key
		var value, from any
		if w.found != nil {
			value, from = w.found[key].value, w.found[key].from
		}
		r = append(r, field{name, value}, field{name + "_FROM", from})
		if slices.Contains(scriptKeys, key) {
			order := field{name + "_ORDER", nil}
			if names, err := w.found[key].scripts(key); err == nil && w.found != nil {
				order.value = strings.Join(names, ",")
			}
			r = append(r, order)
		}
	}
	return r
}

func instanceShow(ctx context.Context, c *call) error {
	m, pings, err := c.machineAndPing(ctx, c.args[0])
	if err != nil && m.id == "" {
		return err
	}
	if err != nil {
		log.Printf("SSM is not read, which needs the right ssm:DescribeInstanceInformation: %v", err)
	}
	op, err := c.operatorView(ctx, m)
	if err != nil {
		return err
	}
	r := record{{"INSTANCE_ID", m.id}, {"NAME", m.name}, {"EC2_STATE", m.state}}
	r = append(r, ssmFields(pings, m.id)...)
	r = append(r, newMachinePage(m, pings[m.id].last, time.Now()).fields()...)
	r = append(r, op.operatorFields(true)...)
	identities, problems, err := c.installationFields(ctx, m)
	if err != nil {
		return err
	}
	r = append(r, identities...)
	r = append(r, op.definitionOutputFields(true)...)
	return c.print(append(r, field{"ERRORS", op.errs}, field{"WARNINGS", appendUnique(op.warns, problems...)}))
}

func unknownInstance(id string) string {
	return "EC2 does not know " + id + " in this region. Verify the account and region. Only use instance forget " + id + " when EC2 confirms termination."
}

// label is how the lines of the output name an instance.
func (m machine) label() string {
	if m.name == "" {
		return m.id
	}
	return m.id + " (" + m.name + ")"
}

// writeHold gives each hold or standby write its own identity, even within one S3 timestamp.
// A zero over means the key must still be absent.
func (a *account) writeHold(ctx context.Context, id, kind string, over object) (string, error) {
	if over.found && over.etag == "" {
		return "", fmt.Errorf("%s: hold has no ETag", id)
	}
	token := kind + " " + rand.Text()
	if err := a.put(ctx, instanceFile(id, "hold"), []byte(token), &over); err != nil {
		return "", err
	}
	return token, nil
}

func (a *account) readHold(ctx context.Context, id string) (object, error) {
	o, err := a.bucket.read(ctx, instanceFile(id, "hold"))
	if err != nil {
		return object{}, fmt.Errorf("%s: could not verify hold, so do not reboot: %w", id, err)
	}
	return o, nil
}

func (a *account) verifyWrittenHold(ctx context.Context, id, token string) error {
	o, err := a.readHold(ctx, id)
	if err != nil {
		return err
	}
	if !o.found {
		return fmt.Errorf("%s: hold is missing after write, so do not reboot", id)
	}
	if string(o.data) != token {
		return fmt.Errorf("%s: hold changed after write, so do not reboot", id)
	}
	return nil
}

func (a *account) verifyHold(ctx context.Context, id string, want object) error {
	got, err := a.readHold(ctx, id)
	if err != nil {
		return err
	}
	if want.found && want.etag == "" {
		return fmt.Errorf("%s: hold has no ETag, so do not reboot", id)
	}
	if got.found != want.found || got.etag != want.etag {
		return fmt.Errorf("%s: hold changed, so do not reboot", id)
	}
	return nil
}

func (a *account) deleteHold(ctx context.Context, m machine) error {
	if !m.holdVersion.found || m.holdVersion.etag == "" {
		return fmt.Errorf("%s: missing original hold ETag, so do not reboot", m.id)
	}
	key := instanceFile(m.id, "hold")
	delete(a.objects, key)
	if err := a.deleteIfMatch(ctx, key, m.holdVersion.etag); err != nil {
		var changed changedError
		if errors.As(err, &changed) {
			return fmt.Errorf("%s: hold changed during delete, so do not reboot", m.id)
		}
		return fmt.Errorf("%s: could not clear hold, so do not reboot: %w", m.id, err)
	}
	return nil
}

// instanceHold writes or refreshes hold for every ID before EC2 is read, then optionally reboots.
// hold wins over a broken request, a pending install and every warning. hold --reboot never asks for --yes.
func instanceHold(ctx context.Context, c *call) error {
	var failed error
	tokens := make(map[string]string)
	for _, id := range c.args {
		old, err := c.readHold(ctx, id)
		if err == nil {
			tokens[id], err = c.writeHold(ctx, id, "hold", old)
		}
		if err == nil {
			err = c.verifyWrittenHold(ctx, id, tokens[id])
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("%s: %w", id, err))
		}
	}
	if failed != nil {
		return fmt.Errorf("not every file was written, and nothing was rebooted:\n%w", failed)
	}
	const done = "hold is set"

	known, err := c.instances(ctx, "instance-id", c.args...)
	if err != nil {
		for _, id := range c.args {
			c.say("%s: %s. Next boot: not read", id, done)
		}
		if !c.reboot {
			log.Print(err)
			return nil
		}
		return fmt.Errorf("the files are written, but nothing was rebooted: %w", err)
	}
	var noEffect bool
	var toReboot []machine
	var notRunning []string
	for _, id := range c.args {
		inst, found := known[id]
		m := machine{id: id, instance: inst, known: found}
		if !m.known {
			c.say("%s: %s, but %s: this has no effect on that machine", m.label(), done, "EC2 does not know it")
			noEffect = true
			continue
		}
		if b := c.blind(m); b != "" {
			c.say("%s: %s, but %s: this has no effect on that machine", m.label(), done, b)
			noEffect = true
			continue
		}
		// The request below hold is only diagnostic. Unreadable settings must not block recovery.
		fresh := c.fresh()
		entries, err := fresh.list(ctx, instanceFile(id, ""))
		if err != nil {
			return fmt.Errorf("%s: could not check hold after write: %w", id, err)
		}
		files := folders(entries)[id]
		if !filePresent(files, "hold") {
			return fmt.Errorf("%s: hold is missing after write, so do not reboot", id)
		}
		held, err := fresh.machineOf(ctx, id, inst, true, files)
		if err == nil {
			var errs, warns []string
			_, errs, warns, err = fresh.evaluateOperator(ctx, held)
			for _, w := range append(warns, errs...) {
				c.say("%s: warning: %s", m.label(), w)
			}
		}
		if err != nil {
			c.say("%s: warning: could not check the request under hold: %v", m.label(), err)
		}
		c.say("%s: %s. Next boot: stage 0 stays in memory and touches no disk (hold)", m.label(), done)
		if !c.reboot {
			continue
		}
		if m.state != "running" {
			notRunning = append(notRunning, m.label()+" is "+m.state+", so it cannot be rebooted")
			continue
		}
		m.files, m.hold = files, true
		toReboot = append(toReboot, m)
	}
	if noEffect {
		return refusal{msg: "the files are written, but not every instance reads them. Nothing was rebooted"}
	}
	if !c.reboot {
		return nil
	}
	if notRunning != nil {
		return refusal{msg: fmt.Sprintf("the files are written, but nothing was rebooted: %s.", strings.Join(notRunning, "; "))}
	}
	return c.reboot1by1(ctx, toReboot, func(m machine) (machine, error) {
		return m, c.verifyWrittenHold(ctx, m.id, tokens[m.id])
	}, done)
}

// reboot1by1 checks the right to reboot, then writes and reboots one instance after the other, so that
// a failure in the middle leaves the rest as they were. write returns the machine as verified after the write.
func (c *call) reboot1by1(ctx context.Context, machines []machine, write func(machine) (machine, error), done string) error {
	var ids []string
	for _, m := range machines {
		ids = append(ids, m.id)
	}
	if c.reboot {
		if err := c.account.reboot(ctx, true, ids...); err != nil {
			return fmt.Errorf("nothing was rebooted: %w", err)
		}
	}
	for i, m := range machines {
		verified, err := write(m)
		if err == nil && c.reboot {
			if len(machines) == 1 {
				c.statusBeforeReboot = verified.files["status"]
			}
			if err = c.account.reboot(ctx, false, m.id); err != nil && !verified.hold && operatorInstallPending(verified) {
				err = fmt.Errorf("%s and %s was NOT rebooted: the next reboot, whoever makes it, starts the install. Run ec2-install-boot instance show %s\n%w",
					done, m.id, m.id, err)
			} else if err == nil {
				c.say("%s: rebooted", m.label())
			}
		}
		if err != nil {
			if rest := ids[i+1:]; len(rest) > 0 {
				err = fmt.Errorf("%w\nNot done: %s", err, strings.Join(rest, " "))
			}
			return err
		}
	}
	return nil
}

func operatorRequestDone(req operatorRequest) string {
	if req.install == 0 {
		return bootMark(req.boot) + " is set"
	}
	var parts []string
	if req.install&1 != 0 {
		parts = append(parts, "disk 1 install is set")
	}
	if req.install&2 != 0 {
		parts = append(parts, "disk 2 install is set")
	}
	return strings.Join(parts, ", ")
}

func instanceSet(ctx context.Context, c *call) error {
	disk := c.disk
	if !c.diskGiven {
		disk = 1
	}
	if disk != 1 && disk != 2 {
		return errors.New("nothing was written: --disk must be 1 or 2")
	}
	machines, err := c.look(ctx, c.args)
	if err != nil {
		return fmt.Errorf("nothing was written: %w", err)
	}
	if err := c.checkKeys(ctx, c.given); err != nil {
		return err
	}
	// Every file is read and checked before the first is written.
	edits := make([]edit, len(machines))
	for i, m := range machines {
		if !m.known {
			return errors.New("nothing was written: " + unknownInstance(m.id))
		}
		if why := c.blind(m); why != "" {
			return fmt.Errorf("nothing was written: %s: %s", m.id, why)
		}
		if err := c.checkAssignment(ctx, m); err != nil {
			return fmt.Errorf("nothing was written: %w", err)
		}
		if edits[i], err = c.edit(ctx, instanceDiskDefinitionFile(m.id, disk)); err != nil {
			return fmt.Errorf("nothing was written: %w", err)
		}
	}
	for i, m := range machines {
		if _, err := c.recheckAssignment(ctx, m); err != nil {
			return err
		}
		if err := c.put(ctx, edits[i].key, []byte(edits[i].d.String()), &edits[i].old); err != nil {
			if rest := c.args[i+1:]; len(rest) > 0 {
				err = fmt.Errorf("%w\nNot done: %s", err, strings.Join(rest, " "))
			}
			return err
		}
		for _, change := range edits[i].changes {
			c.say("%s: %s", m.label(), change)
		}
		err = c.reportInstanceSettingsWrite(ctx, m, disk, edits[i].d.String())
		if err == nil {
			_, err = c.recheckAssignment(ctx, m)
		}
		if err != nil {
			if rest := c.args[i+1:]; len(rest) > 0 {
				err = fmt.Errorf("%w\nNot done: %s", err, strings.Join(rest, " "))
			}
			return err
		}
	}
	return nil
}

// Bind the preview to the whole batch before any write or EC2 dry run.
// Check an echoed approval even if the new request no longer needs a warning.
func (c *call) actionConfirmation(ctx context.Context, action string, reqs []operatorRequest, machines []machine, cautions []string) (string, error) {
	if c.confirmation == "" && (c.yes || len(cautions) == 0) {
		return "", nil
	}
	hash := sha256.New()
	fmt.Fprintf(hash, "%q %q %q %t %d %d %q %q", c.name, c.ec2.Options().Region, action, c.reboot, c.disk, c.installNextboot, c.definition, fmt.Sprint(reqs))
	for i, m := range machines {
		fmt.Fprintf(hash, " %q %q %q %q %q", m.id, m.member.Marker, m.member.RoleID, m.requestVersions,
			[]string{m.status.word, m.status.boot, m.status.disk1, m.status.disk2})

		// Reboot and clear-hold keep each machine's own request. A held reboot cannot install.
		mask := reqs[i].install
		if action == "instance clear-hold" || action == "instance reboot" && !m.hold {
			mask = operatorRequestFromFiles(m.files).install
		}
		for disk := 1; disk <= 2; disk++ {
			if mask&(1<<(disk-1)) == 0 {
				continue
			}
			ans, err := c.lookupKeys(ctx, instanceDiskDefinitionFile(m.id, disk), m.verifiedRole())
			if err != nil {
				return "", fmt.Errorf("nothing was written: %w", err)
			}
			fmt.Fprintf(hash, " disk%d", disk)
			for _, key := range keys[1:] {
				fmt.Fprintf(hash, " %q=%q", key, ans.found[key].value)
			}
		}
	}
	fmt.Fprintf(hash, " %q", cautions)
	token := fmt.Sprintf("%x", hash.Sum(nil))
	if c.confirmation != "" && c.confirmation != token {
		return "", changedError("the preview for " + action)
	}
	return token, nil
}

func instanceReboot(ctx context.Context, c *call) error {
	c.reboot = true
	return c.executeOperatorRebootClearHold(ctx, false)
}

func instanceClearHold(ctx context.Context, c *call) error {
	return c.executeOperatorRebootClearHold(ctx, true)
}

func afterClearHold(m machine, clearHold bool) machine {
	if clearHold {
		m.files = maps.Clone(m.files)
		delete(m.files, "hold")
		m.hold = false
		m.holdVersion = object{}
	}
	return m
}

// executeOperatorRebootClearHold validates every instance, removes hold only when asked, and reboots through EC2 when --reboot or reboot.
// Reboot changes no S3 object. clear-hold deletes hold only.
func (c *call) executeOperatorRebootClearHold(ctx context.Context, clearHold bool) error {
	machines, err := c.look(ctx, c.args)
	if err != nil {
		return fmt.Errorf("nothing was written: %w", err)
	}
	var refused, cautions []string
	for _, m := range machines {
		refuse := func(why string) { refused = append(refused, m.label()+": "+why) }
		caution := func(why string) { cautions = append(cautions, m.label()+": "+why) }
		switch {
		case !m.known:
			refuse(unknownInstance(m.id))
			continue
		case c.blind(m) != "":
			refuse(c.blind(m))
			continue
		case c.reboot && m.state != "running":
			refuse("it is " + m.state + ", so it cannot be rebooted")
		}
		if err := c.checkAssignment(ctx, m); err != nil {
			return fmt.Errorf("nothing was written: %w", err)
		}
		after := afterClearHold(m, clearHold)
		state, errs, warns, err := c.evaluateOperator(ctx, after)
		if err != nil {
			return fmt.Errorf("nothing was written: %w", err)
		}
		if why := prepareIdleProblem(m); why != "" {
			refuse(why)
			continue
		}
		if state == 0 {
			refuse(strings.Join(errs, "; "))
			continue
		}
		// A hold keeps the memory OS in control even when the request underneath is broken.
		for _, w := range append(warns, errs...) {
			c.say("%s: warning: %s", m.label(), w)
		}
		if msg := operatorPendingInstallCaution(after); msg != "" {
			caution(msg)
		}
		if c.reboot && m.hold && !clearHold {
			caution("it is on hold since " + m.files["hold"].UTC().Format(time.RFC3339) + ": somebody may be at work on it")
		}
	}
	if refused != nil {
		return refusal{msg: "nothing was written:\n" + strings.Join(refused, "\n")}
	}
	if len(machines) > 1 && c.reboot {
		cautions = append(cautions, fmt.Sprintf("this is for %d instances", len(machines)))
	}
	action := "instance reboot"
	if clearHold {
		action = "instance clear-hold"
	}
	confirmation, err := c.actionConfirmation(ctx, action, make([]operatorRequest, len(machines)), machines, cautions)
	if err != nil {
		return err
	}
	if cautions != nil && !c.yes {
		var rows []record
		for _, m := range machines {
			rows = append(rows, record{{"INSTANCE_ID", m.id}, {"NAME", m.name}, {"EC2_STATE", m.state},
				{"NEXT_BOOT", operatorCurrentNextSentence(afterClearHold(m, clearHold))}})
		}
		if err := c.printTable(rows); err != nil {
			return err
		}
		return refusal{yes: true, confirmation: confirmation, msg: fmt.Sprintf("nothing was written:\n%s\nTo go on: %s --yes", strings.Join(cautions, "\n"), c.typed)}
	}
	done := "nothing is written"
	if clearHold {
		done = "hold is removed"
	}
	return c.reboot1by1(ctx, machines, func(m machine) (machine, error) {
		if clearHold && filePresent(m.files, "hold") {
			// Do not release a new install that arrived after the operator's confirmation.
			current, _, problems, err := c.readbackOperatorMachine(ctx, m)
			if err != nil {
				return machine{}, fmt.Errorf("%s: could not verify S3 before clearing hold: %w", m.id, err)
			}
			if key := operatorMarkerMismatch(m.files, current.files); key != "" {
				return machine{}, fmt.Errorf("%s: %s changed, so do not reboot. Run ec2-install-boot instance show %s", m.id, key, m.id)
			}
			if len(problems) != 0 {
				return machine{}, operatorRequestRefused(m.id, problems)
			}
			if err := c.deleteHold(ctx, m); err != nil {
				return machine{}, err
			}
		}
		out, state, errs, err := c.readbackOperatorMachine(ctx, m)
		if err != nil {
			return machine{}, fmt.Errorf("%s: could not verify S3, so do not reboot: %w", m.id, err)
		}
		if state == 0 {
			return machine{}, fmt.Errorf("%s: invalid S3 request, so do not reboot: %s. Run ec2-install-boot instance show %s",
				m.id, strings.Join(errs, "; "), m.id)
		}
		want := afterClearHold(m, clearHold)
		if key := operatorMarkerMismatch(want.files, out.files); key != "" {
			return machine{}, fmt.Errorf("%s: %s changed, so do not reboot. Run ec2-install-boot instance show %s", m.id, key, m.id)
		}
		c.say("%s: %s. Next boot: %s", out.label(), done, operatorCurrentNextSentence(out))
		return out, c.verifyHold(ctx, m.id, want.holdVersion)
	}, done)
}

// instanceBoot writes one boot target (section 2) and removes hold, install and nextboot it does not want.
func instanceBoot(ctx context.Context, c *call) error {
	return c.executeOperatorRequest(ctx, operatorRequest{boot: c.disk})
}

// instanceInstall writes boot/disk0 with install and nextboot (section 2).
func instanceInstall(ctx context.Context, c *call) error {
	if c.installMask <= 0 || c.installMask > 3 {
		return errors.New("nothing was written: no disk is selected for install")
	}
	return c.executeOperatorRequest(ctx, operatorRequest{boot: 0, install: c.installMask, nextboot: c.installNextboot})
}

// executeOperatorRequest validates every instance, then writes one complete S3 request per instance.
func (c *call) executeOperatorRequest(ctx context.Context, req operatorRequest) error {
	machines, err := c.look(ctx, c.args)
	if err != nil {
		return fmt.Errorf("nothing was written: %w", err)
	}
	var refused, cautions []string
	next := make([]string, len(machines))
	reqs := make([]operatorRequest, len(machines))
	for i, m := range machines {
		refuse := func(why string) { refused = append(refused, m.label()+": "+why) }
		switch {
		case !m.known:
			refuse(unknownInstance(m.id))
			continue
		case c.blind(m) != "":
			refuse(c.blind(m))
			continue
		case c.reboot && m.state != "running":
			refuse("it is " + m.state + ", so it cannot be rebooted")
		}
		reqs[i] = req
		preview, state, errs, warns, err := c.checkOperatorRequest(ctx, m, req)
		if err != nil {
			return fmt.Errorf("nothing was written: %w", err)
		}
		next[i] = operatorCurrentNextSentence(preview)
		for _, w := range warns {
			c.say("%s: warning: %s", m.label(), w)
		}
		if state == 0 || len(errs) > 0 {
			refuse(strings.Join(errs, "; "))
			continue
		}
		if req.install != 0 {
			if err := c.checkSelectedInstallDisks(ctx, m, &reqs[i], refuse); err != nil {
				return fmt.Errorf("nothing was written: %w", err)
			}
			for _, why := range operatorInstallWipeCautions(m, req.install, req.nextboot) {
				cautions = append(cautions, m.label()+": "+why)
			}
		}
	}
	if refused != nil {
		return refusal{msg: "nothing was written:\n" + strings.Join(refused, "\n")}
	}
	if len(machines) > 1 && req.install != 0 {
		cautions = append(cautions, fmt.Sprintf("this is for %d instances", len(machines)))
	}
	action := "instance boot"
	if req.install != 0 {
		action = "instance install"
	}
	confirmation, err := c.actionConfirmation(ctx, action, reqs, machines, cautions)
	if err != nil {
		return err
	}
	if cautions != nil && !c.yes {
		var rows []record
		for i, m := range machines {
			rows = append(rows, record{{"INSTANCE_ID", m.id}, {"NAME", m.name}, {"EC2_STATE", m.state},
				{"NEXT_BOOT", next[i]}})
		}
		if err := c.printTable(rows); err != nil {
			return err
		}
		return refusal{yes: true, confirmation: confirmation, msg: fmt.Sprintf("nothing was written:\n%s\nTo go on: %s --yes", strings.Join(cautions, "\n"), c.typed)}
	}
	done := operatorRequestDone(req)
	return c.reboot1by1(ctx, machines, func(m machine) (machine, error) {
		i := slices.IndexFunc(machines, func(other machine) bool { return other.id == m.id })
		out, err := c.writeOperatorRequest(ctx, m, reqs[i])
		if err != nil {
			return machine{}, err
		}
		c.say("%s: %s. Next boot: %s", out.label(), done, operatorCurrentNextSentence(out))
		return out, c.verifyHold(ctx, m.id, object{})
	}, done)
}

// checkSelectedInstallDisks finds the image pair of each disk that req installs and pins both images
// by digest. A tag that moves after the confirmation then changes nothing. A disk whose request is
// already in S3 keeps its own pair.
func (c *call) checkSelectedInstallDisks(ctx context.Context, m machine, req *operatorRequest, refuse func(string)) error {
	for _, disk := range []int{1, 2} {
		if req.install&(1<<(disk-1)) == 0 {
			continue
		}
		pair := &req.pairs[disk-1]
		from := [2]string{instanceFile(m.id, installFile(disk)), instanceFile(m.id, installFile(disk))}
		if req.keep {
			pending, err := c.pendingInstall(ctx, m, disk)
			if err != nil {
				return err
			}
			*pair = pending
		} else {
			ans, err := c.lookupKeys(ctx, instanceDiskDefinitionFile(m.id, disk), m.verifiedRole())
			if err != nil {
				return err
			}
			if ans.broken != "" {
				continue // the request check has reported it
			}
			one, two := ans.found["STAGE1_IMAGE"], ans.found["STAGE2_IMAGE"]
			pair.Stage1Image, pair.Stage2Image = one.value, two.value
			from = [2]string{one.from, two.from}
			if w := mixedPair(ans.found); w != "" {
				c.say("%s: disk %d warning: %s", m.label(), disk, w)
			}
		}
		for _, image := range []struct {
			name   string
			digest *string
		}{{pair.Stage1Image, &pair.Stage1Digest}, {pair.Stage2Image, &pair.Stage2Digest}} {
			if image.name == "" {
				continue
			}
			ref := image.name
			if *image.digest != "" {
				ref = pinnedImage(image.name, *image.digest)
			}
			v := c.judge(ctx, ref)
			switch {
			case v.missing != "":
				refuse(fmt.Sprintf("disk %d: %s", disk, v.missing))
			case v.unchecked != "" && *image.digest == "":
				refuse(fmt.Sprintf("disk %d: cannot read the digest of %s, which the install request must hold: %s", disk, image.name, v.unchecked))
			case v.unchecked != "":
				c.say("%s: disk %d not checked: %s", m.label(), disk, v.unchecked)
			default:
				*image.digest = v.digest
			}
		}
		does := "installs"
		if lost := installedDiskImage(m, disk); lost != "" && lost != diskImageUnknown {
			does = "wipes " + lost + " and installs"
		}
		c.say("%s: disk %d %s stage 1 %s (%s) and stage 2 %s (%s)",
			m.label(), disk, does, pair.Stage1Image, from[0], pair.Stage2Image, from[1])
	}
	return nil
}

func installNextSentence(req operatorRequest) string {
	if req.nextboot == 0 {
		return "the memory OS installs, then stays"
	}
	return fmt.Sprintf("the memory OS installs, then boots disk %d", req.nextboot)
}

func forgetFileRank(name string) int {
	switch name {
	case "install", "disk1/install", "disk2/install":
		return 0
	case "hold":
		return 2
	default:
		return 1
	}
}

// instanceForgetCLI checks every ID and lists every folder before the first delete.
// Only EC2 termination authorizes retirement. Never delete the claim under used/.
func instanceForgetCLI(ctx context.Context, c *call) error {
	known, err := c.instances(ctx, "instance-id", c.args...)
	if err != nil {
		return fmt.Errorf("nothing was deleted: %w", err)
	}
	var machines []machine
	for _, id := range c.args {
		i, ok := known[id]
		m := machine{id: id, instance: i}
		if !ok {
			return refusal{msg: fmt.Sprintf("nothing was deleted: EC2 does not know %s in this region. EC2 must confirm it is terminated", id)}
		}
		if i.state != "terminated" {
			return refusal{msg: fmt.Sprintf("nothing was deleted: %s is %s in EC2. Only terminated instances can be forgotten", m.label(), i.state)}
		}
		machines = append(machines, m)
	}
	return c.withMembershipLock(ctx, func() error {
		return c.forgetTerminated(ctx, machines)
	})
}

func (c *call) forgetTerminated(ctx context.Context, machines []machine) error {
	for i, m := range machines {
		entries, err := c.listObjects(ctx, instanceFile(m.id, ""), true)
		if err != nil {
			return fmt.Errorf("nothing was deleted: %w", err)
		}
		machines[i].files = folders(entries)[m.id]
		machines[i].holdVersion = listedHold(entries, m.id)
	}
	for _, m := range machines {
		names := slices.SortedFunc(maps.Keys(m.files), func(a, b string) int {
			if order := forgetFileRank(a) - forgetFileRank(b); order != 0 {
				return order
			}
			return strings.Compare(a, b)
		})
		for _, name := range names {
			if name == "hold" {
				if err := c.deleteHold(ctx, m); err != nil {
					return err
				}
				continue
			}
			if err := c.delete(ctx, instanceFile(m.id, name)); err != nil {
				return err
			}
		}
		c.say("%s: deleted %d files: %s", m.label(), len(names), strings.Join(names, " "))
	}
	return nil
}

// operatorRequest is one complete S3 request for boot, install, and nextboot (section 2).
// install is a bitmask: 1 disk 1, 2 disk 2. nextboot is 0, 1, or 2.
type operatorRequest struct {
	boot     int
	install  int
	nextboot int
	keep     bool            // continue the install requests that are already in S3
	pairs    [2]installation // the images of each install. The ID is made when the request is written
}

func bootMark(disk int) string {
	switch disk {
	case 1:
		return bootDisk1
	case 2:
		return bootDisk2
	default:
		return bootDisk0
	}
}

func bootKeysIn(files map[string]time.Time) []string {
	var keys []string
	for k := range files {
		if strings.HasPrefix(k, "boot/") {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

// applyOperatorRequestFiles updates files to match req. It drops every boot/* object, both install and
// nextboot sets, and hold. Settings, status, and other keys stay.
func applyOperatorRequestFiles(files map[string]time.Time, req operatorRequest, at time.Time) {
	for k := range files {
		if strings.HasPrefix(k, "boot/") {
			delete(files, k)
		}
	}
	files[bootMark(req.boot)] = at
	for _, k := range []string{"disk1/install", "disk2/install", "disk1/nextboot", "disk2/nextboot", "hold"} {
		delete(files, k)
	}
	if req.install&1 != 0 {
		files["disk1/install"] = at
	}
	if req.install&2 != 0 {
		files["disk2/install"] = at
	}
	switch req.nextboot {
	case 1:
		files["disk1/nextboot"] = at
	case 2:
		files["disk2/nextboot"] = at
	}
}

// previewOperatorRequest returns the machine after req, without reading S3 again.
func previewOperatorRequest(m machine, req operatorRequest) machine {
	out := m
	out.files = maps.Clone(m.files)
	// Replacing the boot marker hides the evidence that the first install finished.
	if !m.stillPreparing() {
		delete(out.files, "prepare")
	}
	applyOperatorRequestFiles(out.files, req, time.Now())
	if !req.keep {
		out.planned = req.install
	}
	out.hold = false
	out.holdVersion = object{}
	return out
}

// checkOperatorRequest previews req and runs evaluateOperator on the result.
func (a *account) checkOperatorRequest(ctx context.Context, m machine, req operatorRequest) (preview machine, state int, errs, warns []string, err error) {
	if req.boot < 0 || req.boot > 2 || req.install < 0 || req.install > 3 || req.nextboot < 0 || req.nextboot > 2 {
		err = fmt.Errorf("%s: invalid disk selection", m.id)
		return
	}
	if err = a.checkAssignment(ctx, m); err != nil {
		return
	}
	preview = previewOperatorRequest(m, req)
	state, errs, warns, err = a.evaluateOperator(ctx, preview)
	return preview, state, errs, warns, err
}

func filePresent(files map[string]time.Time, name string) bool {
	_, ok := files[name]
	return ok
}

func operatorRequestRefused(id string, errs []string) error {
	msg := strings.Join(errs, "; ")
	if msg == "" {
		msg = "the request matches no valid state"
	}
	return fmt.Errorf("%s: nothing was written, so do not reboot: %s", id, msg)
}

func (a *account) putInstanceMark(ctx context.Context, id, rel string, body []byte) error {
	key := instanceFile(id, rel)
	o, err := a.read(ctx, key)
	if err != nil {
		return err
	}
	return a.put(ctx, key, body, &o)
}

func (a *account) deleteInstanceMark(ctx context.Context, id, rel string) error {
	return a.delete(ctx, instanceFile(id, rel))
}

// writeOperatorRequest writes one complete request (section 3), re-lists from S3, and checks the readback.
// It never reboots. On failure it returns an error that names the instance so the caller does not reboot.
func (a *account) writeOperatorRequest(ctx context.Context, m machine, req operatorRequest) (machine, error) {
	current, err := a.recheckAssignment(ctx, m)
	if err != nil {
		return machine{}, fmt.Errorf("%s: could not verify membership, so do not reboot: %w", m.id, err)
	}
	if key := operatorMarkerMismatch(m.files, current.files); key != "" {
		return machine{}, fmt.Errorf("%s: %s changed, so do not reboot", m.id, key)
	}
	preview, state, errs, _, err := a.fresh().checkOperatorRequest(ctx, current, req)
	if err != nil {
		return machine{}, err
	}
	if state == 0 || len(errs) > 0 {
		return machine{}, operatorRequestRefused(m.id, errs)
	}

	if err := a.verifyHold(ctx, m.id, m.holdVersion); err != nil {
		return machine{}, err
	}
	if filePresent(current.files, "prepare") && (req.boot != 0 || !current.stillPreparing()) {
		m, err = a.finishPreparation(ctx, current)
		if err != nil {
			return machine{}, fmt.Errorf("%s: could not finish preparation, so do not reboot: %w", current.id, err)
		}
		if key := operatorMarkerMismatch(current.files, m.files); key != "" {
			return machine{}, fmt.Errorf("%s: %s changed, so do not reboot", m.id, key)
		}
	}
	wantBoot := bootMark(req.boot)
	bodies := map[string]string{} // what the readback must find
	for _, disk := range []int{1, 2} {
		if req.install&(1<<(disk-1)) != 0 && !req.keep {
			install := req.pairs[disk-1]
			install.ID = newInstallationID()
			key := installFile(disk)
			if _, err := parseInstallation(instanceFile(m.id, key), install.bytes()); err != nil {
				return machine{}, fmt.Errorf("%s: nothing was written: %w", m.id, err)
			}
			bodies[key] = string(install.bytes())
		}
	}
	var bootBody []byte
	if wantBoot == bootDisk0 {
		bodies[bootDisk0] = rand.Text()
		bootBody = []byte(bodies[bootDisk0])
	}
	if err := a.putInstanceMark(ctx, m.id, wantBoot, bootBody); err != nil {
		return machine{}, fmt.Errorf("%s: could not finish updating boot/, so do not reboot: %w", m.id, err)
	}
	for _, k := range bootKeysIn(m.files) {
		if k == wantBoot {
			continue
		}
		if err := a.deleteInstanceMark(ctx, m.id, k); err != nil {
			return machine{}, fmt.Errorf("%s: could not finish updating boot/, so do not reboot: %w", m.id, err)
		}
	}

	for _, action := range []string{"nextboot", "install"} {
		for _, disk := range []string{"disk1/", "disk2/"} {
			key := disk + action
			if filePresent(m.files, key) && !filePresent(preview.files, key) {
				if err := a.deleteInstanceMark(ctx, m.id, key); err != nil {
					return machine{}, fmt.Errorf("%s: could not clear %s, so do not reboot: %w", m.id, key, err)
				}
			}
		}
		for _, disk := range []string{"disk1/", "disk2/"} {
			key := disk + action
			body, replace := bodies[key]
			if filePresent(preview.files, key) && (replace || !filePresent(m.files, key)) {
				if action == "install" {
					if _, err := a.recheckAssignment(ctx, m); err != nil {
						return machine{}, fmt.Errorf("cannot set %s, so do not reboot: %w", key, err)
					}
				}
				if err := a.putInstanceMark(ctx, m.id, key, []byte(body)); err != nil {
					return machine{}, fmt.Errorf("%s: could not set %s, so do not reboot: %w", m.id, key, err)
				}
			}
		}
	}

	if heldAt, held := m.files["hold"]; held {
		// Verify the complete request under hold before releasing it.
		preview.files["hold"] = heldAt
		if _, err := a.verifyOperatorRequest(ctx, m, preview.files, bodies); err != nil {
			return machine{}, err
		}
		delete(preview.files, "hold")
		if _, err := a.recheckAssignment(ctx, m); err != nil {
			return machine{}, fmt.Errorf("cannot release hold, so do not reboot: %w", err)
		}
		if err := a.deleteHold(ctx, m); err != nil {
			return machine{}, fmt.Errorf("wrote the request but could not release it: %w", err)
		}
	}

	return a.verifyOperatorRequest(ctx, m, preview.files, bodies)
}

func (a *account) verifyOperatorRequest(ctx context.Context, m machine, want map[string]time.Time, bodies map[string]string) (machine, error) {
	out, state, errs, err := a.readbackOperatorMachine(ctx, m)
	if err != nil {
		return machine{}, fmt.Errorf("%s: wrote the request but could not read it back, so do not reboot: %w", m.id, err)
	}
	if state == 0 || len(errs) > 0 {
		return machine{}, fmt.Errorf("%s: wrote the request but it does not match a valid state after readback, so do not reboot: %s. Run ec2-install-boot instance show %s",
			m.id, strings.Join(errs, "; "), m.id)
	}
	if key := operatorMarkerMismatch(want, out.files); key != "" {
		return machine{}, fmt.Errorf("%s: %s changed during the write, so do not reboot. Run ec2-install-boot instance show %s", m.id, key, m.id)
	}
	for _, key := range slices.Sorted(maps.Keys(bodies)) {
		got, found, err := a.fresh().get(ctx, instanceFile(m.id, key))
		if err != nil {
			return machine{}, fmt.Errorf("%s: wrote the request but could not read %s back, so do not reboot: %w", m.id, key, err)
		}
		if !found || string(got) != bodies[key] {
			return machine{}, fmt.Errorf("%s: %s changed during the write, so do not reboot. Run ec2-install-boot instance show %s", m.id, key, m.id)
		}
	}
	return out, nil
}

func operatorMarkerKeys() []string {
	return []string{bootDisk0, bootDisk1, bootDisk2, "disk1/install", "disk2/install", "disk1/nextboot", "disk2/nextboot", "hold"}
}

func operatorMarkerMismatch(want, got map[string]time.Time) string {
	for _, key := range operatorMarkerKeys() {
		if filePresent(got, key) != filePresent(want, key) {
			return key
		}
	}
	return ""
}

func (a *account) readbackOperatorMachine(ctx context.Context, m machine) (machine, int, []string, error) {
	out, err := a.recheckAssignment(ctx, m)
	if err != nil {
		return machine{}, 0, nil, err
	}
	state, errs, _, err := a.fresh().evaluateOperator(ctx, out)
	if err != nil {
		return machine{}, 0, nil, err
	}
	return out, state, errs, nil
}
