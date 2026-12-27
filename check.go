//go:build !stage1

package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const e4NoStatusWarn = "status is missing or not valid, so the utility cannot tell which disks have an OS"

// evaluateOperator classifies the files of one machine (section 2) and reports E4–E6. It uses
// machine.files as the only source of request files. hold keeps state 1 even when errors are
// reported. Invalid unheld requests are never returned as a valid state.
func (a *account) evaluateOperator(ctx context.Context, m machine) (state int, errs, warns []string, err error) {
	names := slices.Sorted(maps.Keys(m.files))
	state, errs, warns = classifyRequest(names)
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

	for disk := 1; disk <= 2; disk++ {
		if !install(disk) {
			continue
		}
		ans, err := a.lookupKeys(ctx, instanceDiskDefinitionFile(m.id, disk), m.instance.group)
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

func disk2Requested(names []string) bool {
	return slices.Contains(names, bootDisk2) || slices.Contains(names, "disk2/install") || slices.Contains(names, "disk2/nextboot")
}

func disk2Participating(names []string) bool {
	return disk2Requested(names) || slices.Contains(names, "disk2/definition.env")
}

// instanceLayoutKey is a current object name under instances/<id>/ (section 1).
func instanceLayoutKey(rel string) bool {
	switch rel {
	case "hold", "status":
		return true
	case bootDisk0, bootDisk1, bootDisk2:
		return true
	case "disk1/install", "disk1/nextboot", "disk2/install", "disk2/nextboot":
		return true
	case "disk1/definition.env", "disk2/definition.env":
		return true
	}
	return false
}

const retiredInstanceObject = "nothing reads an object with this name. Delete it, or give it the right name"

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
		case len(parts) == 3 && parts[0] == "definitions" && parts[2] == "definition.env":
			if err := c.checkFile(ctx, e.key, find); err != nil {
				return err
			}
		case len(parts) == 4 && parts[0] == "instances" && validID.MatchString(parts[1]) &&
			(parts[2] == "disk1" || parts[2] == "disk2") && parts[3] == "definition.env":
			if err := c.checkFile(ctx, e.key, find); err != nil {
				return err
			}
		case len(parts) == 2 && parts[0] == "scripts":
		default:
			instID, rel, under := strings.Cut(strings.TrimPrefix(e.key, "instances/"), "/")
			if under && validID.MatchString(instID) {
				switch {
				case instanceLayoutKey(rel):
				case slices.Contains([]string{"definition.env", "local", "install", "report"}, rel):
					find("WARNING", e.key, retiredInstanceObject)
				}
				continue
			}
			find("WARNING", e.key, retiredInstanceObject)
		}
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
	for _, m := range machines {
		object := "instance " + m.label()
		if !m.known || !m.live() {
			find("WARNING", object, "it is gone, and its folder is still there. ec2-install-boot instance forget "+m.id)
			_, _, warns := classifyRequest(slices.Sorted(maps.Keys(m.files)))
			appendOperatorFindings(find, object, nil, warns)
			continue
		}
		find("ERROR", object, c.blind(m))
		if m.definition == "default" && m.group != "default" && m.group != "" && !slices.Contains(names, m.group) {
			find("WARNING", object, fmt.Sprintf("its tag %s is %s, but there is no definition with that name, so it uses default", groupTag, m.group))
		}
		_, opErrs, opWarns, err := c.evaluateOperator(ctx, m)
		if err != nil {
			return err
		}
		appendOperatorFindings(find, object, opErrs, opWarns)
		for disk := 1; disk <= 2; disk++ {
			key := fmt.Sprintf("disk%d/install", disk)
			if set, ok := m.files[key]; ok && m.state == "running" && time.Since(set) > lateInstall {
				now, _ := m.now()
				find("WARNING", object, fmt.Sprintf("%s was set %s ago and is still there (%s). Its next boot: ec2-install-boot instance show %s", key, age(set), now, m.id))
			}
		}
		c.checkAnswer(ctx, object, m.answer, find)
		if disk2Participating(slices.Sorted(maps.Keys(m.files))) {
			m2, err := c.machineOfDisk(ctx, m.id, m.instance, true, m.files, 2)
			if err != nil {
				return err
			}
			c.checkAnswer(ctx, object, m2.answer, find)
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
