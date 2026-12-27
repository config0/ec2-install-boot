//go:build !stage1

package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// answer is what the definition files give, and the mistakes in them.
type answer struct {
	found     map[string]setting
	broken    string   // the mistake that makes the lookup fail. Then each boot without hold ends in stage 0
	noStage0  []string // a list of scripts is not valid, or one of STAGE0_SCRIPTS is missing: stage 0 stays. Stage 1 does not look
	noInstall []string // an image or one of STAGE2_SCRIPTS is missing: an install stops before the first write
}

// lookupKeysAt is the definition lookup through a reader only. The operator and the memory OS share it.
func lookupKeysAt(ctx context.Context, s reader, ownKey, group string) (answer, error) {
	var w answer
	files, err := filesOf(ctx, s, ownKey, group)
	var wrong mistake
	if errors.As(err, &wrong) {
		w.broken = string(wrong)
		return w, nil
	}
	if err != nil {
		return w, err
	}
	w.found = settings(files)
	w.noInstall = present(noImage(w.found, files))
	for _, key := range scriptKeys {
		list := w.found[key]
		names, err := list.scripts(key)
		if err != nil {
			w.noStage0 = append(w.noStage0, err.Error())
		}
		for _, name := range names {
			_, there, err := s.get(ctx, scriptFile(name))
			if err != nil {
				return w, err
			}
			if there {
				continue
			}
			missing := fmt.Sprintf("%s has %s=%s, but %s does not exist", list.from, key, list.value, scriptFile(name))
			if key == "STAGE0_SCRIPTS" {
				w.noStage0 = append(w.noStage0, missing)
			} else {
				w.noInstall = append(w.noInstall, missing)
			}
		}
	}
	return w, nil
}

// lookupKeys is the lookup of the instance, for the operator: a mistake is part of the answer.
func (a *account) lookupKeys(ctx context.Context, ownKey, group string) (answer, error) {
	return lookupKeysAt(ctx, a, ownKey, group)
}

func (w answer) mistakes() []string {
	return slices.Concat(present(w.broken), w.noStage0, w.noInstall)
}

// present returns the strings that are not empty.
func present(all ...string) []string {
	return slices.DeleteFunc(all, func(s string) bool { return s == "" })
}

// machine is one instance as the operator sees it: what EC2 says, and what its folder in the bucket says.
type machine struct {
	id string
	instance
	known                bool                 // EC2 knows the instance
	files                map[string]time.Time // the files in instances/<id>/, and when each was written
	hold, local, install bool
	answer
	definition string // the definition it uses. Empty: its own file is broken
	report     report
	status     status // instances/<id>/status when it is listed
}

// machineOf reads what the bucket says about one instance. Settings come from disk 1.
func (a *account) machineOf(ctx context.Context, id string, i instance, known bool, files map[string]time.Time) (machine, error) {
	return a.machineOfDisk(ctx, id, i, known, files, 1)
}

// machineOfDisk is machineOf for one OS disk's definition.env.
func (a *account) machineOfDisk(ctx context.Context, id string, i instance, known bool, files map[string]time.Time, disk int) (machine, error) {
	if files == nil {
		files = map[string]time.Time{} // it has no folder yet
	}
	m := machine{id: id, instance: i, known: known, files: files}
	_, m.hold = files["hold"]
	_, m.local = files["local"]
	_, m.install = files["install"]
	own := instanceDiskDefinitionFile(id, disk)
	ownName := fmt.Sprintf("disk%d/definition.env", disk)
	if _, ok := files[ownName]; !ok {
		a.objects[own] = object{} // the listing says so already
	}
	if _, ok := files["report"]; ok {
		data, _, err := a.get(ctx, instanceFile(id, "report"))
		if err != nil {
			return m, err
		}
		m.report = parseReport(data)
	}
	if _, ok := files["status"]; ok {
		data, _, err := a.get(ctx, instanceFile(id, "status"))
		if err != nil {
			return m, err
		}
		m.status = parseStatus(data)
	}
	var err error
	if m.answer, err = a.lookupKeys(ctx, own, i.group); err != nil {
		return m, err
	}
	m.definition, err = a.definitionOf(ctx, own, i.group)
	return m, err
}

// disk2DeviceNames are how EC2 can attach disk 2 (section 4). Data disks use other names.
var disk2DeviceNames = []string{"/dev/sdc", "/dev/xvdc"}

// disk2Attached says if EC2 shows a volume at disk 2's device name.
func disk2Attached(i instance) bool {
	return slices.ContainsFunc(i.volumes, func(d string) bool { return slices.Contains(disk2DeviceNames, d) })
}

// disk2Counts says if disk 2's definition lookup can apply: the volume is attached, or disk 2 has its own file.
func disk2Counts(i instance, files map[string]time.Time) bool {
	if disk2Attached(i) {
		return true
	}
	if files == nil {
		return false
	}
	_, ok := files["disk2/definition.env"]
	return ok
}

// diskDefinition is the lookup of one OS disk: the name it uses, if it participates, and if a
// participating disk has a broken own file so the name is not known.
type diskDefinition struct {
	name    string
	counts  bool
	unknown bool
}

// definitionOnDisk looks up the definition of one OS disk independently of the other.
func (a *account) definitionOnDisk(ctx context.Context, id string, i instance, files map[string]time.Time, disk int) (diskDefinition, error) {
	var d diskDefinition
	if disk == 2 && !disk2Counts(i, files) {
		return d, nil
	}
	d.counts = true
	ownKey := instanceDiskDefinitionFile(id, disk)
	own, _, err := readFile(ctx, a, ownKey)
	if errors.As(err, new(mistake)) {
		d.unknown = true
		return d, nil
	}
	if err != nil {
		return d, err
	}
	if own.d["DEFINITION"] != "" {
		d.name = own.d["DEFINITION"]
		return d, nil
	}
	d.name, err = a.definitionInherited(ctx, i.group)
	return d, err
}

func (a *account) definitionsOnDisks(ctx context.Context, m machine) (disk1, disk2 diskDefinition, err error) {
	disk1, err = a.definitionOnDisk(ctx, m.id, m.instance, m.files, 1)
	if err != nil {
		return disk1, disk2, err
	}
	disk2, err = a.definitionOnDisk(ctx, m.id, m.instance, m.files, 2)
	return disk1, disk2, err
}

// definitionOfDisk is definitionOnDisk for callers that only need the name.
func (a *account) definitionOfDisk(ctx context.Context, id string, i instance, files map[string]time.Time, disk int) (string, error) {
	d, err := a.definitionOnDisk(ctx, id, i, files, disk)
	return d.name, err
}

// usesDefinition says if a live instance names the definition on disk 1 or on disk 2 when disk 2 counts.
func (a *account) usesDefinition(ctx context.Context, m machine, name string) (bool, error) {
	d1, d2, err := a.definitionsOnDisks(ctx, m)
	if err != nil {
		return false, err
	}
	return d1.name == name || d2.name == name, nil
}

// machineUsesScript says if the effective script lists on disk 1 or on disk 2 when disk 2 counts name the script.
func (a *account) machineUsesScript(ctx context.Context, m machine, script string) (bool, error) {
	for disk := 1; disk <= 2; disk++ {
		if disk == 2 && !disk2Counts(m.instance, m.files) {
			continue
		}
		w, err := a.lookupKeys(ctx, instanceDiskDefinitionFile(m.id, disk), m.instance.group)
		if err != nil {
			return false, err
		}
		for _, key := range scriptKeys {
			list := w.found[key]
			names, err := list.scripts(key)
			if err != nil {
				raw := strings.FieldsFunc(list.value, func(r rune) bool { return !validName.MatchString("x" + string(r)) })
				if slices.Contains(raw, script) {
					return true, nil
				}
				continue
			}
			if slices.Contains(names, script) {
				return true, nil
			}
		}
	}
	return false, nil
}

// definitionInherited is the group-id tag definition, or else the default.
func (a *account) definitionInherited(ctx context.Context, group string) (string, error) {
	if group != "" {
		if _, found, err := a.get(ctx, definitionFile(group)); found || err != nil {
			return group, err
		}
	}
	return "default", nil
}

// definitionOf names the definition that an instance uses: that of its file ownKey, or else that of
// its group-id tag if there is one with that name, or else the default.
func (a *account) definitionOf(ctx context.Context, ownKey, group string) (string, error) {
	own, _, err := readFile(ctx, a, ownKey)
	if errors.As(err, new(mistake)) {
		return "", nil
	}
	if err != nil || own.d["DEFINITION"] != "" {
		return own.d["DEFINITION"], err
	}
	return a.definitionInherited(ctx, group)
}

// look reads the instances named on the command line, in that order.
func (a *account) look(ctx context.Context, ids []string) ([]machine, error) {
	known, err := a.instances(ctx, "instance-id", ids...)
	if err != nil {
		return nil, err
	}
	var machines []machine
	for _, id := range ids {
		entries, err := a.list(ctx, instanceFile(id, ""))
		if err != nil {
			return nil, err
		}
		i, ok := known[id]
		m, err := a.machineOf(ctx, id, i, ok, folders(entries)[id])
		if err != nil {
			return nil, err
		}
		machines = append(machines, m)
	}
	return machines, nil
}

// folders sorts a listing of instances/ by instance.
func folders(entries []entry) map[string]map[string]time.Time {
	found := map[string]map[string]time.Time{}
	for _, e := range entries {
		rel, ok := strings.CutPrefix(e.key, "instances/")
		if !ok {
			continue
		}
		id, name, _ := strings.Cut(rel, "/")
		if found[id] == nil {
			found[id] = map[string]time.Time{}
		}
		found[id][name] = e.modified
	}
	return found
}

// blind says why the instance cannot read this bucket, and what to do. Empty: EC2 shows no reason.
func (a *account) blind(m machine) string {
	switch {
	case !m.live():
		return "it is " + m.state
	case m.instance.bucket == "":
		return "it has no tag " + bucketTag + ": add the tag, and reboot it"
	case m.instance.bucket != a.name:
		return "its tag " + bucketTag + " names another bucket, " + m.instance.bucket
	case !m.tags:
		return "tags are not allowed in its metadata: aws ec2 modify-instance-metadata-options --instance-id " + m.id +
			" --instance-metadata-tags enabled"
	case !m.profile:
		return "it has no instance profile, so no rights in S3"
	}
	return ""
}

// What now says about an instance.
const (
	nowUnknown = "unknown: no report"
	nowRuns    = "stage 0 runs"
	nowStays   = "stage 0 stays"
	nowLeft    = "left stage 0"
	nowNotYet  = "has not reached stage 0 yet"
)

// now says where the instance is, as far as its report tells, and since when. S3 gives all the times,
// so the clock of the instance does not matter. A hold or an install that is newer than the last
// "left" has not been seen by stage 0: without this an old "left" would look like a success.
func (m machine) now() (string, time.Time) {
	reported := m.files["report"]
	switch m.report.word {
	case runs:
		return nowRuns, reported
	case stays:
		return nowStays, reported
	case left:
		for _, file := range []string{"hold", "install"} {
			if m.files[file].After(reported) {
				return nowNotYet, m.files[file]
			}
		}
		return nowLeft, reported
	}
	return nowUnknown, time.Time{}
}

// The words for what the next boot does.
const (
	nextHold    = "hold"         // stage 0 stays and touches no disk
	nextInstall = "install"      // stage 0 wipes disk 1 and installs
	nextScripts = "scripts"      // stage 0 runs STAGE0_SCRIPTS. The bucket cannot tell if one of them calls the built-in flow
	nextStage2  = "stage2"       // stage 2 boots. The bucket cannot tell when stage 0 stays for what is on disk 0
	nextFails   = "stage0-fails" // stage 0 stays and says why
)

// next says what the next boot does: one of the words, and a sentence. The decisions are those of
// stage0.sh and stage1.sh. test/boot.sh compares the word with what the machine then does.
func (m machine) next() (word, sentence string) {
	installs := m.install && !m.local
	stage2 := "stage 2 boots by " + m.found["TRANSITION"].value
	if m.local {
		stage2 += " (local)"
	}
	if m.local && m.install {
		stage2 += ". install is left in S3"
	}
	now, _ := m.now()
	switch {
	case m.hold:
		return nextHold, "stage 0 stays in memory and touches no disk (hold)"
	case m.broken != "":
		return nextFails, "stage 0 stays and says why: " + m.broken
	case !installs && (now == nowLeft || now == nowNotYet):
		return nextStage2, stage2 // stage 0 does not run
	case len(m.noStage0) > 0:
		return nextFails, "stage 0 stays and writes nothing: " + strings.Join(m.noStage0, "; ")
	}
	// What the built-in flow of stage 0 does.
	switch {
	case installs && len(m.noInstall) > 0:
		word, sentence = nextFails, "stays and writes nothing: "+strings.Join(m.noInstall, "; ")
	case installs:
		word, sentence = nextInstall, "wipes disk 1, installs "+m.found["STAGE2_IMAGE"].value+" with stage 1 "+
			m.found["STAGE1_IMAGE"].value+", and "+stage2
	default:
		word, sentence = nextStage2, "boots stage 1, and "+stage2+
			". Stage 0 stays when disk 0 has no stage 1, and once to say why stage 1 failed"
	}
	if names, _ := m.found["STAGE0_SCRIPTS"].scripts(""); names != nil {
		return nextScripts, "stage 0 runs " + strings.Join(names, ", ") + ", and stays when none of them calls the built-in flow. The flow " + sentence
	}
	return word, "stage 0 " + sentence
}

func operatorInstallPending(m machine) bool {
	_, a := m.files["disk1/install"]
	_, b := m.files["disk2/install"]
	return a || b
}

// operatorPendingInstallCaution is why reboot or clear-hold needs --yes when an install waits. Empty: no install is waiting.
func operatorPendingInstallCaution(m machine) string {
	if !operatorInstallPending(m) || filePresent(m.files, "hold") {
		return ""
	}
	var disks []string
	for _, disk := range []int{1, 2} {
		if filePresent(m.files, fmt.Sprintf("disk%d/install", disk)) {
			disks = append(disks, fmt.Sprintf("disk %d", disk))
		}
	}
	return fmt.Sprintf("a pending install would wipe %s at the next boot. To cancel it and stay in the memory OS, run ec2-install-boot instance boot %s --disk 0",
		strings.Join(disks, " and "), m.id)
}

func operatorCurrentNextSentence(m machine) string {
	if _, ok := m.files["hold"]; ok {
		return "the memory OS stays (hold)"
	}
	if operatorInstallPending(m) {
		if nb := pendingNextboot(m); nb != "" {
			return fmt.Sprintf("the memory OS installs, then boots %s", nb)
		}
		return "the memory OS installs, then stays"
	}
	switch requestedBoot(m) {
	case "disk1":
		return "boots disk 1"
	case "disk2":
		return "boots disk 2"
	default:
		return "stays in the memory OS"
	}
}

// pendingInstallReboot says why reboot, clear-hold --reboot and clear-local --reboot must stop.
// hold --reboot and local --reboot may still reboot: they do not install.
func pendingInstallReboot(m machine) string {
	word, _ := m.next()
	goOn := "To go on with the install: ec2-install-boot instance install " + m.id + " --reboot. To cancel it: ec2-install-boot instance clear-install " + m.id
	if m.wipes() {
		return "a pending install, set " + age(m.files["install"]) + " ago, would wipe disk 1 at the next boot. " + goOn
	}
	if word == nextFails {
		if p := strings.Join(m.mistakes(), "; "); p != "" {
			return "install is set, but stage 0 cannot install yet: " + p + ". " + goOn
		}
	}
	return "install is set in S3. Only instance install --reboot goes on with it; instance hold --reboot and instance local --reboot reboot without installing. " + goOn
}

// wipes says if the next boot can wipe disk 1. With STAGE0_SCRIPTS that is up to the scripts.
func (m machine) wipes() bool {
	word, _ := m.next()
	return word == nextInstall || word == nextScripts && m.install && !m.local && len(m.noInstall) == 0
}

// with is the machine after a file is set or removed.
func (m machine) with(file string, set bool) machine {
	switch file {
	case "hold":
		m.hold = set
	case "local":
		m.local = set
	case "install":
		m.install = set
	}
	return m
}

// problems is everything that keeps the instance from doing what the files ask for.
func (a *account) problems(m machine) []string {
	if !m.known {
		return m.mistakes()
	}
	return append(present(a.blind(m)), m.mistakes()...)
}

// mixedPair warns about a stage 1 and a stage 2 that are not set in the same place. Empty: they are.
func mixedPair(found map[string]setting) string {
	one, two := found["STAGE1_IMAGE"], found["STAGE2_IMAGE"]
	if found["TRANSITION"].value != "switchroot" || one.value == "" || two.value == "" || one.from == two.from {
		return ""
	}
	return fmt.Sprintf("STAGE1_IMAGE comes from %s and STAGE2_IMAGE from %s: with switchroot stage 2 runs on the kernel of stage 1, "+
		"so set both in one place, from the same build", one.from, two.from)
}

const diskImageUnknown = "unknown"

// operatorView is what instance show and instance list print. evaluateOperator runs once per machine.
type operatorView struct {
	state             int
	errs, warns       []string
	sync              string
	requestedBoot     string
	currentBoot       string
	disk1, disk2      string
	disk1Install      bool
	disk2Install      bool
	disk1InstallSince time.Time
	disk2InstallSince time.Time
	nextboot          string
	hold              bool
	holdSince         time.Time
	statusWord        string
	statusSince       time.Time
	statusCommit      string
	statusLog         []string
	disk1Def          diskDefinition
	disk2Def          diskDefinition
	disk1Settings     answer
	disk2Settings     answer
	disk2Active       bool
}

func requestedBoot(m machine) string {
	if _, ok := m.files["hold"]; ok {
		return "disk0"
	}
	if _, ok := m.files[bootDisk1]; ok {
		return "disk1"
	}
	if _, ok := m.files[bootDisk2]; ok {
		return "disk2"
	}
	return "disk0"
}

// operatorSync implements section 8. Empty: status is not known.
func operatorSync(m machine) string {
	if m.status.word == "" {
		return ""
	}
	statusAt := m.files["status"]
	if requestedBoot(m) != m.status.boot {
		return "needs a reboot"
	}
	for _, key := range []string{"hold", bootDisk0, bootDisk1, bootDisk2, "disk1/install", "disk2/install"} {
		if t, ok := m.files[key]; ok && !statusAt.IsZero() && t.After(statusAt) {
			return "needs a reboot"
		}
	}
	return "in sync"
}

func installedDiskImage(m machine, disk int) string {
	if m.status.word == "" {
		return diskImageUnknown
	}
	if disk == 1 {
		return m.status.disk1
	}
	return m.status.disk2
}

func statusFileTime(m machine) time.Time {
	if t := m.files["status"]; !t.IsZero() {
		return t
	}
	if m.status.time != "" {
		if t, err := time.Parse(time.RFC3339, m.status.time); err == nil {
			return t
		}
	}
	return time.Time{}
}

func bootNewerThanStatus(m machine) bool {
	statusAt := statusFileTime(m)
	if statusAt.IsZero() {
		return false
	}
	for _, key := range []string{bootDisk1, bootDisk2, bootDisk0} {
		if t, ok := m.files[key]; ok && t.After(statusAt) {
			return true
		}
	}
	return false
}

// runningOSEvidence is which OS is up from the machine the operator loaded (section 8), not a preview.
type runningOSEvidence struct {
	Disk    int  // 0 memory OS, 1 or 2 installed OS
	Certain bool // false when status is missing, invalid or disagrees with a newer boot/ marker
}

func operatorRunningOS(m machine) runningOSEvidence {
	if m.status.word == "" {
		return runningOSEvidence{}
	}
	req := requestedBoot(m)
	stale := req != m.status.boot && bootNewerThanStatus(m)
	if m.status.word == runs || m.status.word == stays {
		if stale && (req == "disk1" || req == "disk2") {
			return runningOSEvidence{}
		}
		return runningOSEvidence{Certain: true}
	}
	if m.status.word != starts {
		return runningOSEvidence{}
	}
	if stale {
		return runningOSEvidence{}
	}
	switch m.status.boot {
	case "disk1":
		return runningOSEvidence{Disk: 1, Certain: true}
	case "disk2":
		return runningOSEvidence{Disk: 2, Certain: true}
	default:
		return runningOSEvidence{Certain: true}
	}
}

func operatorOSMayRun(m machine) bool {
	run := operatorRunningOS(m)
	if run.Certain {
		return run.Disk != 0
	}
	if m.status.word == "" {
		switch requestedBoot(m) {
		case "disk1", "disk2":
			return true
		}
		return false
	}
	if bootNewerThanStatus(m) {
		if diskHasInstalledOS(m, 1) || diskHasInstalledOS(m, 2) {
			return true
		}
		switch requestedBoot(m) {
		case "disk1", "disk2":
			return true
		}
	}
	return false
}

func operatorInstallDiskMayWipeRunning(m machine, disk int) bool {
	run := operatorRunningOS(m)
	if run.Certain && run.Disk == disk {
		return true
	}
	if m.status.word == "" && requestedBoot(m) == fmt.Sprintf("disk%d", disk) {
		return true
	}
	if !run.Certain {
		if diskHasInstalledOS(m, disk) {
			return true
		}
		if bootNewerThanStatus(m) && requestedBoot(m) == fmt.Sprintf("disk%d", disk) {
			return true
		}
	}
	return false
}

// operatorInstallWipeCautions is why setup, deploy and instance install need --yes before they wipe (sections 10–11).
func operatorInstallWipeCautions(m machine, installMask int, nextboot int) []string {
	var reasons []string
	for _, disk := range []int{1, 2} {
		if installMask&(1<<(disk-1)) == 0 {
			continue
		}
		if !operatorInstallDiskMayWipeRunning(m, disk) {
			continue
		}
		run := operatorRunningOS(m)
		if run.Certain && run.Disk == disk {
			reasons = append(reasons, fmt.Sprintf("disk %d runs now, and the install wipes it", disk))
		} else {
			reasons = append(reasons, fmt.Sprintf("disk %d may run now, and the install wipes it", disk))
		}
	}
	if nextboot == 0 && operatorOSMayRun(m) {
		reasons = append(reasons, "no next boot disk is set, so after the install the machine stays in the memory OS while an OS runs now")
	}
	return reasons
}

// runningOSDisk is 1 or 2 when the running OS is known (section 8). Else 0.
func (m machine) runningOSDisk() int {
	run := operatorRunningOS(m)
	if run.Certain {
		return run.Disk
	}
	return 0
}

func pendingNextboot(m machine) string {
	if _, ok := m.files["disk1/nextboot"]; ok {
		return "disk1"
	}
	if _, ok := m.files["disk2/nextboot"]; ok {
		return "disk2"
	}
	return ""
}

func appendUnique(dst []string, items ...string) []string {
	for _, item := range items {
		if item == "" || slices.Contains(dst, item) {
			continue
		}
		dst = append(dst, item)
	}
	return dst
}

func (a *account) operatorView(ctx context.Context, m machine) (operatorView, error) {
	state, errs, warns, err := a.evaluateOperator(ctx, m)
	if err != nil {
		return operatorView{}, err
	}
	_, hold := m.files["hold"]
	v := operatorView{
		state:         state,
		errs:          append([]string{}, errs...),
		warns:         append([]string{}, warns...),
		sync:          operatorSync(m),
		requestedBoot: requestedBoot(m),
		disk1:         installedDiskImage(m, 1),
		disk2:         installedDiskImage(m, 2),
		nextboot:      pendingNextboot(m),
		hold:          hold,
		holdSince:     m.files["hold"],
		statusWord:    m.status.word,
		statusCommit:  m.status.commit,
		statusLog:     append([]string{}, m.status.lines...),
	}
	if m.status.word != "" {
		v.currentBoot = m.status.boot
		v.statusSince = m.files["status"]
	} else {
		v.currentBoot = diskImageUnknown
	}
	_, v.disk1Install = m.files["disk1/install"]
	v.disk1InstallSince = m.files["disk1/install"]
	_, v.disk2Install = m.files["disk2/install"]
	v.disk2InstallSince = m.files["disk2/install"]
	v.disk1Def, v.disk2Def, err = a.definitionsOnDisks(ctx, m)
	if err != nil {
		return operatorView{}, err
	}
	v.disk1Settings = m.answer
	v.disk2Active = disk2Counts(m.instance, m.files)
	if v.disk2Active {
		v.disk2Settings, err = a.lookupKeys(ctx, instanceDiskDefinitionFile(m.id, 2), m.instance.group)
		if err != nil {
			return operatorView{}, err
		}
	}
	if m.known {
		v.errs = appendUnique(v.errs, a.blind(m))
	}
	v.errs = appendUnique(v.errs, m.mistakes()...)
	if v.disk2Active {
		v.errs = appendUnique(v.errs, v.disk2Settings.mistakes()...)
	}
	if w := mixedPair(v.disk1Settings.found); w != "" {
		v.warns = appendUnique(v.warns, w)
	}
	if v.disk2Active {
		if w := mixedPair(v.disk2Settings.found); w != "" {
			v.warns = appendUnique(v.warns, w)
		}
	}
	return v, nil
}

// The list shows definition names. The detailed view also gives the settings and their sources.
func (v operatorView) definitionOutputFields(detail bool) record {
	r := record{{"DISK1_DEFINITION", orNil(v.disk1Def.name)}, {"DISK2_DEFINITION", orNil(v.disk2Def.name)}}
	if detail {
		r = append(r, v.disk1Settings.fields("DISK1_")...)
		r = append(r, v.disk2Settings.fields("DISK2_")...)
	}
	return r
}

func (v operatorView) operatorFields(detail bool) record {
	r := record{
		{"SYNC", v.sync},
		{"STATE", v.state},
		{"STATUS", v.statusWord},
		{"CURRENT_BOOT", v.currentBoot},
		{"REQUESTED_BOOT", v.requestedBoot},
		{"DISK1", v.disk1},
		{"DISK2", v.disk2},
		{"HOLD", v.hold},
		{"DISK1_INSTALL", v.disk1Install},
		{"DISK2_INSTALL", v.disk2Install},
		{"NEXTBOOT", v.nextboot},
	}
	if detail {
		r = append(r, field{"HOLD_SINCE", v.holdSince},
			field{"DISK1_INSTALL_SINCE", v.disk1InstallSince},
			field{"DISK2_INSTALL_SINCE", v.disk2InstallSince},
			field{"STATUS_SINCE", v.statusSince},
			field{"STATUS_COMMIT", v.statusCommit},
			field{"STATUS_LOG", v.statusLog})
	}
	return r
}
