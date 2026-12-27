//go:build !stage1

package main

import (
	"context"
	"crypto/rand"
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
			byID[id] = nil // no folder: everything comes from its group-id tag or the default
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
		if err != nil {
			return nil, err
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
	machines, err := c.fleet(ctx)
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
	for _, m := range machines {
		if (c.definition != "" || c.ids) && !c.uses(m) {
			continue
		}
		if c.definition != "" {
			d1, d2, err := c.definitionsOnDisks(ctx, m)
			if err != nil {
				return err
			}
			uses := d1.name == c.definition || d2.name == c.definition
			if !uses {
				if d1.unknown || d2.unknown {
					log.Printf("%s is left out, because its definition is not known: %s", m.id, m.broken)
				}
				continue
			}
		}
		if c.ids {
			if m.state == "running" {
				c.say("%s", m.id)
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
		p.status = "not registered"
	}
	return record{{"SSM", p.status}, {"SSM_LAST_PING", p.last}}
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
	machines, err := c.look(ctx, c.args)
	if err != nil {
		return err
	}
	m := machines[0]
	if !m.known {
		return errors.New(unknownInstance(m.id))
	}
	pings, err := c.pings(ctx, m.id)
	if err != nil {
		log.Printf("SSM is not read, which needs the right ssm:DescribeInstanceInformation: %v", err)
	}
	op, err := c.operatorView(ctx, m)
	if err != nil {
		return err
	}
	r := record{{"INSTANCE_ID", m.id}, {"NAME", m.name}, {"EC2_STATE", m.state}, {"GROUP_ID", m.group}}
	r = append(r, ssmFields(pings, m.id)...)
	r = append(r, op.operatorFields(true)...)
	r = append(r, op.definitionOutputFields(true)...)
	return c.print(append(r, field{"ERRORS", op.errs}, field{"WARNINGS", op.warns}))
}

func unknownInstance(id string) string {
	return "EC2 does not know " + id + " in this region. If it is gone, remove its folder: ec2-install-boot instance forget " + id
}

// label is how the lines of the output name an instance.
func (m machine) label() string {
	if m.name == "" {
		return m.id
	}
	return m.id + " (" + m.name + ")"
}

// instanceHold writes or refreshes hold for every ID before EC2 is read, then optionally reboots.
// hold wins over a broken request, a pending install and every warning. hold --reboot never asks for --yes.
func instanceHold(ctx context.Context, c *call) error {
	var failed error
	for _, id := range c.args {
		if err := c.put(ctx, instanceFile(id, "hold"), nil, nil); err != nil {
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
	return c.reboot1by1(ctx, toReboot, func(m machine) error {
		_, found, err := c.bucket.get(ctx, instanceFile(m.id, "hold"))
		if err != nil {
			return fmt.Errorf("%s: could not verify hold before reboot: %w", m.id, err)
		}
		if !found {
			return fmt.Errorf("%s: hold is missing after write, so do not reboot. Run ec2-install-boot instance show %s", m.id, m.id)
		}
		return nil
	}, done)
}

// safer runs hold, local and clear-install. They make an instance safer, so they write first and look
// afterwards: nothing stops the write, only the reboot can be left out.
func safer(name string, set bool) func(context.Context, *call) error {
	return func(ctx context.Context, c *call) error {
		var failed error
		held := map[string]bool{}
		for _, id := range c.args {
			var err error
			if set {
				// A file that is there already stays, with its age.
				if err = c.put(ctx, instanceFile(id, name), nil, &object{}); errors.As(err, new(changedError)) {
					held[id], err = name == "hold", nil
				}
			} else {
				err = c.delete(ctx, instanceFile(id, name))
			}
			if err != nil {
				failed = errors.Join(failed, fmt.Errorf("%s: %w", id, err))
			}
		}
		if failed != nil {
			return fmt.Errorf("not every file was written, and nothing was rebooted:\n%w", failed)
		}
		done := name + " is set, from the next boot on"
		if !set {
			done = name + " is removed, from the next boot on. An install that runs now goes on"
		}

		machines, err := c.look(ctx, c.args)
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
		var why []string // why nothing is rebooted
		passable := true // "yes" does not pass a machine that cannot be rebooted
		noEffect := false
		for i, m := range machines {
			if !m.known {
				c.say("%s: %s, but %s: this has no effect on that machine", m.label(), done, "EC2 does not know it")
				noEffect = true
			} else if b := c.blind(m); b != "" {
				c.say("%s: %s, but %s: this has no effect on that machine", m.label(), done, b)
				noEffect = true
			} else {
				m, err = c.loadReportIfListed(ctx, m)
				if err != nil {
					return fmt.Errorf("the files are written, but the next boot could not be read: %w", err)
				}
				machines[i] = m
				_, sentence := m.next()
				c.say("%s: %s. Next boot: %s", m.label(), done, sentence)
				if c.reboot && m.state != "running" {
					why, passable = append(why, m.label()+" is "+m.state), false
				} else if c.reboot && !c.yes && (held[m.id] || name != "hold" && m.hold) {
					why = append(why, m.label()+" was on hold already, since "+m.files["hold"].UTC().Format(time.RFC3339)+": somebody may be at work on it")
				}
			}
		}
		if noEffect {
			return refusal{msg: "the files are written, but not every instance reads them. Nothing was rebooted"}
		}
		if !c.reboot {
			return nil
		}
		if len(machines) > 1 && !c.yes {
			why = append(why, fmt.Sprintf("it would reboot %d instances", len(machines)))
		}
		if why != nil {
			return refusal{yes: passable, msg: fmt.Sprintf("the files are written, but nothing was rebooted: %s.\nTo reboot after a warning: %s --yes", strings.Join(why, "; "), c.typed)}
		}
		if err := c.reboot1by1(ctx, machines, func(machine) error { return nil }, done); err != nil {
			return err
		}
		return nil
	}
}

// reboot1by1 checks the right to reboot, then writes and reboots one instance after the other, so that
// a failure in the middle leaves the rest as they were.
func (c *call) reboot1by1(ctx context.Context, machines []machine, write func(machine) error, done string) error {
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
		err := write(m)
		if err == nil && c.reboot {
			if err = c.account.reboot(ctx, false, m.id); err != nil && strings.Contains(done, "install is set") {
				if done == "install is set" {
					err = fmt.Errorf("install is set and %s was NOT rebooted: its next reboot, whoever makes it, wipes disk 1. To cancel: "+
						"ec2-install-boot instance clear-install %s\n%w", m.id, m.id, err)
				} else {
					err = fmt.Errorf("%s and %s was NOT rebooted: the next reboot, whoever makes it, starts the install. Run ec2-install-boot instance show %s\n%w",
						done, m.id, m.id, err)
				}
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

// riskier runs install, clear-hold, clear-local and reboot. Each can wipe a disk or stop a machine,
// so they check every instance before the first write. Without a file it is only a reboot.
func riskier(name string, set bool) func(context.Context, *call) error {
	return func(ctx context.Context, c *call) error {
		if name == "" {
			c.reboot = true
		}
		machines, err := c.look(ctx, c.args)
		if err != nil {
			return fmt.Errorf("nothing was written: %w", err)
		}
		var refused, cautions []string
		for i, m := range machines {
			var err error
			m, err = c.loadReportIfListed(ctx, m)
			if err != nil {
				return fmt.Errorf("nothing was written: %w", err)
			}
			after := m.with(name, set)
			refuse := func(why string) { refused = append(refused, m.label()+": "+why) }
			caution := func(why string) { cautions = append(cautions, m.label()+": "+why) }
			switch {
			case !m.known:
				refuse(unknownInstance(m.id))
				continue
			case c.reboot && m.state != "running":
				refuse("it is " + m.state + ", so it cannot be rebooted")
			}
			// It does not read this bucket, so what its next boot does cannot be seen here.
			if b := c.blind(m); b != "" {
				refuse(b)
			}
			if name == "install" {
				for _, p := range m.mistakes() {
					refuse(p)
				}
				for _, key := range []string{"STAGE1_IMAGE", "STAGE2_IMAGE"} {
					if image := m.found[key].value; image != "" && m.broken == "" {
						v := c.judge(ctx, image)
						if v.missing != "" {
							refuse(v.missing)
						} else if v.unchecked != "" {
							c.say("%s: not checked: %s", m.label(), v.unchecked)
						}
					}
				}
				if w := mixedPair(m.found); w != "" {
					c.say("%s: warning: %s", m.label(), w)
				}
				if len(m.volumes) > 2 {
					c.say("%s: it has the volumes %s. Their labels cannot be seen from here: stage 0 installs on the one labelled TARGET_ROOT, "+
						"or else on a blank one", m.label(), strings.Join(m.volumes, ", "))
				}
				if m.hold || m.local {
					file := "hold"
					if !m.hold {
						file = "local"
					}
					caution(file + " is set, so nothing will be installed until: ec2-install-boot instance clear-" + file + " " + m.id)
				}
			} else if c.reboot && m.install {
				refuse(pendingInstallReboot(m))
			} else if after.wipes() {
				caution("a pending install, set " + age(m.files["install"]) + " ago, would wipe disk 1 at the next boot. To cancel it: " +
					"ec2-install-boot instance clear-install " + m.id)
			}
			if c.reboot && m.hold && name != "hold" && name != "install" {
				caution("it is on hold since " + m.files["hold"].UTC().Format(time.RFC3339) + ": somebody may be at work on it")
			}
			machines[i] = after
		}
		if refused != nil {
			return refusal{msg: "nothing was written:\n" + strings.Join(refused, "\n")}
		}
		if len(machines) > 1 && (c.reboot || name == "install") {
			cautions = append(cautions, fmt.Sprintf("this is for %d instances", len(machines)))
		}
		if cautions != nil && !c.yes {
			var rows []record
			for _, m := range machines {
				_, sentence := m.next()
				rows = append(rows, record{{"INSTANCE_ID", m.id}, {"NAME", m.name}, {"EC2_STATE", m.state}, {"DEFINITION", m.definition}, {"NEXT_BOOT", sentence}})
			}
			if err := c.printTable(rows); err != nil {
				return err
			}
			return refusal{yes: true, msg: fmt.Sprintf("nothing was written:\n%s\nTo go on: %s --yes", strings.Join(cautions, "\n"), c.typed)}
		}
		done := name + " is set"
		if !set {
			done = name + " is removed"
		}
		return c.reboot1by1(ctx, machines, func(m machine) error {
			var err error
			switch {
			case name == "":
				done = "nothing is written"
			case set:
				err = c.put(ctx, instanceFile(m.id, name), nil, nil)
			default:
				err = c.delete(ctx, instanceFile(m.id, name))
			}
			if err == nil {
				loaded, loadErr := c.loadReportIfListed(ctx, m)
				if loadErr != nil {
					return loadErr
				}
				_, sentence := loaded.next()
				c.say("%s: %s. Next boot: %s", m.label(), done, sentence)
			}
			return err
		}, done)
	}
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
		if edits[i], err = c.edit(ctx, instanceDiskDefinitionFile(m.id, disk)); err != nil {
			return fmt.Errorf("nothing was written: %w", err)
		}
	}
	for i, m := range machines {
		if err := c.put(ctx, edits[i].key, []byte(edits[i].d.String()), &edits[i].old); err != nil {
			if rest := c.args[i+1:]; len(rest) > 0 {
				err = fmt.Errorf("%w\nNot done: %s", err, strings.Join(rest, " "))
			}
			return err
		}
		for _, change := range edits[i].changes {
			c.say("%s: %s", m.label(), change)
		}
		if err := c.reportInstanceSettingsWrite(ctx, m, disk, edits[i].d.String()); err != nil {
			if rest := c.args[i+1:]; len(rest) > 0 {
				err = fmt.Errorf("%w\nNot done: %s", err, strings.Join(rest, " "))
			}
			return err
		}
	}
	return nil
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
		after := afterClearHold(m, clearHold)
		state, errs, warns, err := c.evaluateOperator(ctx, after)
		if err != nil {
			return fmt.Errorf("nothing was written: %w", err)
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
	if cautions != nil && !c.yes {
		var rows []record
		for _, m := range machines {
			rows = append(rows, record{{"INSTANCE_ID", m.id}, {"NAME", m.name}, {"EC2_STATE", m.state},
				{"NEXT_BOOT", operatorCurrentNextSentence(afterClearHold(m, clearHold))}})
		}
		if err := c.printTable(rows); err != nil {
			return err
		}
		return refusal{yes: true, msg: fmt.Sprintf("nothing was written:\n%s\nTo go on: %s --yes", strings.Join(cautions, "\n"), c.typed)}
	}
	done := "nothing is written"
	if clearHold {
		done = "hold is removed"
	}
	return c.reboot1by1(ctx, machines, func(m machine) error {
		if clearHold && filePresent(m.files, "hold") {
			// Do not release a new install that arrived after the operator's confirmation.
			current, _, problems, err := c.readbackOperatorMachine(ctx, m)
			if err != nil {
				return fmt.Errorf("%s: could not verify S3 before clearing hold: %w", m.id, err)
			}
			if key := operatorMarkerMismatch(m.files, current.files); key != "" {
				return fmt.Errorf("%s: %s changed, so do not reboot. Run ec2-install-boot instance show %s", m.id, key, m.id)
			}
			if len(problems) != 0 {
				return operatorRequestRefused(m.id, problems)
			}
			if err := c.deleteInstanceMark(ctx, m.id, "hold"); err != nil {
				return fmt.Errorf("%s: could not clear hold, so do not reboot: %w", m.id, err)
			}
		}
		out, state, errs, err := c.readbackOperatorMachine(ctx, m)
		if err != nil {
			return fmt.Errorf("%s: could not verify S3, so do not reboot: %w", m.id, err)
		}
		if state == 0 {
			return fmt.Errorf("%s: invalid S3 request, so do not reboot: %s. Run ec2-install-boot instance show %s",
				m.id, strings.Join(errs, "; "), m.id)
		}
		if key := operatorMarkerMismatch(afterClearHold(m, clearHold).files, out.files); key != "" {
			return fmt.Errorf("%s: %s changed, so do not reboot. Run ec2-install-boot instance show %s", m.id, key, m.id)
		}
		c.say("%s: %s. Next boot: %s", out.label(), done, operatorCurrentNextSentence(out))
		return nil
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
			if err := c.checkSelectedInstallDisks(ctx, m, req.install, refuse); err != nil {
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
	if cautions != nil && !c.yes {
		var rows []record
		for i, m := range machines {
			rows = append(rows, record{{"INSTANCE_ID", m.id}, {"NAME", m.name}, {"EC2_STATE", m.state},
				{"NEXT_BOOT", next[i]}})
		}
		if err := c.printTable(rows); err != nil {
			return err
		}
		return refusal{yes: true, msg: fmt.Sprintf("nothing was written:\n%s\nTo go on: %s --yes", strings.Join(cautions, "\n"), c.typed)}
	}
	done := operatorRequestDone(req)
	return c.reboot1by1(ctx, machines, func(m machine) error {
		out, err := c.writeOperatorRequest(ctx, m, req)
		if err != nil {
			return err
		}
		c.say("%s: %s. Next boot: %s", out.label(), done, operatorCurrentNextSentence(out))
		return nil
	}, done)
}

func (c *call) checkSelectedInstallDisks(ctx context.Context, m machine, mask int, refuse func(string)) error {
	for _, disk := range []int{1, 2} {
		if mask&(1<<(disk-1)) == 0 {
			continue
		}
		ans, err := c.lookupKeys(ctx, instanceDiskDefinitionFile(m.id, disk), m.instance.group)
		if err != nil {
			return err
		}
		for _, key := range []string{"STAGE1_IMAGE", "STAGE2_IMAGE"} {
			if image := ans.found[key].value; image != "" && ans.broken == "" {
				v := c.judge(ctx, image)
				if v.missing != "" {
					refuse(fmt.Sprintf("disk %d: %s", disk, v.missing))
				} else if v.unchecked != "" {
					c.say("%s: disk %d not checked: %s", m.label(), disk, v.unchecked)
				}
			}
		}
		if w := mixedPair(ans.found); w != "" {
			c.say("%s: disk %d warning: %s", m.label(), disk, w)
		}
		s1, s2 := ans.found["STAGE1_IMAGE"], ans.found["STAGE2_IMAGE"]
		lost := installedDiskImage(m, disk)
		if lost != "" && lost != diskImageUnknown {
			c.say("%s: disk %d wipes %s and installs stage 1 %s (%s) and stage 2 %s (%s)",
				m.label(), disk, lost, s1.value, s1.from, s2.value, s2.from)
		} else {
			c.say("%s: disk %d installs stage 1 %s (%s) and stage 2 %s (%s)",
				m.label(), disk, s1.value, s1.from, s2.value, s2.from)
		}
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
// A terminated or missing instance can be forgotten even if its settings cannot be read.
func instanceForgetCLI(ctx context.Context, c *call) error {
	known, err := c.instances(ctx, "instance-id", c.args...)
	if err != nil {
		return fmt.Errorf("nothing was deleted: %w", err)
	}
	var machines []machine
	for _, id := range c.args {
		i, ok := known[id]
		m := machine{id: id, instance: i}
		if ok && i.state != "terminated" {
			return refusal{msg: fmt.Sprintf("nothing was deleted: %s is %s in EC2. Only terminated or missing instances can be forgotten", m.label(), i.state)}
		}
		machines = append(machines, m)
	}
	for i, m := range machines {
		entries, err := c.listObjects(ctx, instanceFile(m.id, ""), true)
		if err != nil {
			return fmt.Errorf("nothing was deleted: %w", err)
		}
		machines[i].files = folders(entries)[m.id]
	}
	for _, m := range machines {
		names := slices.SortedFunc(maps.Keys(m.files), func(a, b string) int {
			if order := forgetFileRank(a) - forgetFileRank(b); order != 0 {
				return order
			}
			return strings.Compare(a, b)
		})
		for _, name := range names {
			if err := c.delete(ctx, instanceFile(m.id, name)); err != nil {
				return err
			}
		}
		c.say("%s: deleted %d files: %s", m.label(), len(names), strings.Join(names, " "))
	}
	return nil
}

// instanceForget deletes install first and hold last: if it stops in the middle, or the instance boots
// just then, a held instance never installs. A hold does not hold an instance whose tag names another
// bucket, or none.
func instanceForget(ctx context.Context, c *call) error {
	machines, err := c.look(ctx, c.args)
	if err != nil {
		return fmt.Errorf("nothing was deleted: %w", err)
	}
	for _, m := range machines {
		if m.known && m.live() && m.instance.bucket == c.name && (m.hold || m.install) {
			return refusal{msg: fmt.Sprintf("nothing was deleted: %s is %s and has hold or install. Run clear-install and clear-hold first", m.label(), m.state)}
		}
	}
	for _, m := range machines {
		order := map[string]int{"install": -1, "hold": 1}
		names := slices.SortedFunc(maps.Keys(m.files), func(a, b string) int {
			return (order[a]-order[b])*2 + strings.Compare(a, b)
		})
		for _, name := range names {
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
	applyOperatorRequestFiles(out.files, req, time.Now())
	out.hold = false
	return out
}

// checkOperatorRequest previews req and runs evaluateOperator on the result.
func (a *account) checkOperatorRequest(ctx context.Context, m machine, req operatorRequest) (preview machine, state int, errs, warns []string, err error) {
	if req.boot < 0 || req.boot > 2 || req.install < 0 || req.install > 3 || req.nextboot < 0 || req.nextboot > 2 {
		err = fmt.Errorf("%s: invalid disk selection", m.id)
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
	preview, state, errs, _, err := a.checkOperatorRequest(ctx, m, req)
	if err != nil {
		return machine{}, err
	}
	if state == 0 || len(errs) > 0 {
		return machine{}, operatorRequestRefused(m.id, errs)
	}

	wantBoot := bootMark(req.boot)
	var disk0RequestID string
	var bootBody []byte
	if wantBoot == bootDisk0 {
		disk0RequestID = rand.Text()
		bootBody = []byte(disk0RequestID)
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
			if filePresent(preview.files, key) && !filePresent(m.files, key) {
				if err := a.putInstanceMark(ctx, m.id, key, nil); err != nil {
					return machine{}, fmt.Errorf("%s: could not set %s, so do not reboot: %w", m.id, key, err)
				}
			}
		}
	}

	if filePresent(m.files, "hold") {
		if err := a.deleteInstanceMark(ctx, m.id, "hold"); err != nil {
			return machine{}, fmt.Errorf("%s: wrote the request but hold is still there, so do not reboot: %w", m.id, err)
		}
	}

	out, state, errs, err := a.readbackOperatorMachine(ctx, m)
	if err != nil {
		return machine{}, fmt.Errorf("%s: wrote the request but could not read it back, so do not reboot: %w", m.id, err)
	}
	if state == 0 || len(errs) > 0 {
		return machine{}, fmt.Errorf("%s: wrote the request but it does not match a valid state after readback, so do not reboot: %s. Run ec2-install-boot instance show %s",
			m.id, strings.Join(errs, "; "), m.id)
	}
	if key := operatorMarkerMismatch(preview.files, out.files); key != "" {
		return machine{}, fmt.Errorf("%s: %s changed during the write, so do not reboot. Run ec2-install-boot instance show %s", m.id, key, m.id)
	}
	if disk0RequestID != "" {
		got, found, err := a.fresh().get(ctx, instanceFile(m.id, bootDisk0))
		if err != nil {
			return machine{}, fmt.Errorf("%s: wrote the request but could not read boot/disk0 back, so do not reboot: %w", m.id, err)
		}
		if !found || string(got) != disk0RequestID {
			return machine{}, fmt.Errorf("%s: boot/disk0 changed during the write, so do not reboot. Run ec2-install-boot instance show %s", m.id, m.id)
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
	fresh := a.fresh()
	entries, err := fresh.list(ctx, instanceFile(m.id, ""))
	if err != nil {
		return machine{}, 0, nil, err
	}
	files := folders(entries)[m.id]
	out, err := fresh.machineOf(ctx, m.id, m.instance, m.known, files)
	if err != nil {
		return machine{}, 0, nil, err
	}
	state, errs, _, err := fresh.evaluateOperator(ctx, out)
	if err != nil {
		return machine{}, 0, nil, err
	}
	return out, state, errs, nil
}
