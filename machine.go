//go:build !stage1

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
)

// answer is what the definition files give, and the mistakes in them.
type answer struct {
	found        map[string]setting
	broken       string   // the mistake that makes the lookup fail. Then each boot without hold ends in stage 0
	noStage0     []string // a list of scripts is not valid, or one of STAGE0_SCRIPTS is missing: stage 0 stays. Stage 1 does not look
	noInstall    []string // an image or one of STAGE2_SCRIPTS is missing: an install stops before the first write
	invalidImage bool     // a set STAGE1_IMAGE or STAGE2_IMAGE is a flag or not a valid OCI reference
}

// lookupKeysAt is the definition lookup through a reader only. The operator and the memory OS share it.
func lookupKeysAt(ctx context.Context, s reader, ownKey, role string) (answer, error) {
	return lookupWithImages(ctx, s, ownKey, role, nil)
}

// lookupPendingInstall is the lookup for an install that waits in S3. The operator confirmed the images in the
// request, so they count and those of the definition files do not. Scripts and the other settings are still live.
// A mistake in the request is part of the answer, and the installation is then empty.
func lookupPendingInstall(ctx context.Context, s reader, id, role string, disk int) (answer, installation, error) {
	ownKey, key := instanceDiskDefinitionFile(id, disk), instanceFile(id, installFile(disk))
	body, _, err := s.get(ctx, key)
	if err != nil {
		return answer{}, installation{}, err
	}
	install, wrong := parseInstallation(key, body)
	if wrong != nil {
		w, err := lookupKeysAt(ctx, s, ownKey, role)
		w.noInstall = append(w.noInstall, wrong.Error())
		return w, installation{}, err
	}
	w, err := lookupWithImages(ctx, s, ownKey, role, map[string]setting{
		"STAGE1_IMAGE": {install.Stage1Image, key}, "STAGE2_IMAGE": {install.Stage2Image, key}})
	return w, install, err
}

// lookupWithImages puts images over what the files say, before it looks for mistakes.
func lookupWithImages(ctx context.Context, s reader, ownKey, role string, images map[string]setting) (answer, error) {
	var w answer
	files, err := filesOf(ctx, s, ownKey, role)
	var wrong mistake
	if errors.As(err, &wrong) {
		w.broken = string(wrong)
		return w, nil
	}
	if err != nil {
		return w, err
	}
	w.found = settings(files)
	live := maps.Clone(w.found)
	maps.Copy(w.found, images)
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
	for _, key := range []string{"STAGE1_IMAGE", "STAGE2_IMAGE"} {
		// A value that is not an image stays a mistake, also when an install uses the images of its request.
		for _, s := range []setting{live[key], images[key]} {
			if s.value == "" {
				continue
			}
			if strings.HasPrefix(s.value, "-") {
				w.noInstall = append(w.noInstall, fmt.Sprintf("%s: %s is %q: looks like a command-line flag", s.from, key, s.value))
				w.invalidImage = true
				continue
			}
			if _, err := name.ParseReference(s.value); err != nil {
				w.noInstall = append(w.noInstall, fmt.Sprintf("%s: %s is %q: %v", s.from, key, s.value, err))
				w.invalidImage = true
			}
		}
	}
	return w, nil
}

// lookupKeys is the lookup of the instance, for the operator: a mistake is part of the answer.
func (a *account) lookupKeys(ctx context.Context, ownKey, role string) (answer, error) {
	return lookupKeysAt(ctx, a, ownKey, role)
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
	member          membership
	memberUnread    bool
	prepareProblem  string
	known           bool                 // EC2 knows the instance
	files           map[string]time.Time // the files in instances/<id>/, and when each was written
	hold            bool
	planned         int      // a preview: the disks whose install request is not in S3 yet, 1 and 2 as bits
	holdVersion     object   // from the initial listing for conditional operator writes
	requestVersions []string // marker names, times and ETags from the same listing
	answer
	status status // instances/<id>/status when it is listed
}

// A reported role can still have a missing claim or a broken marker.
func (m machine) verifiedRole() string {
	if assignmentProblem(m) != "" {
		return ""
	}
	return m.member.Role
}

// Only a failure reading one instance's own files can become a blocked list row.
// Shared role, definition and script reads must still fail the whole command.
type instanceReadError struct{ error }

func (e instanceReadError) Unwrap() error { return e.error }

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
	roles, catalogErr := a.roleCatalog(ctx)
	if catalogErr != nil && !errors.As(catalogErr, new(mistake)) {
		return m, catalogErr
	}
	var err error
	m.member, err = a.membership(ctx, id, roles)
	if err != nil {
		m.memberUnread = true
		return m, instanceReadError{err}
	}
	if catalogErr != nil {
		m.member.Problem = strings.Join(present(catalogErr.Error(), m.member.Problem), "; ")
	}
	if filePresent(files, "prepare") {
		key := instanceFile(id, "prepare")
		o, err := a.read(ctx, key)
		if err != nil {
			return m, instanceReadError{err}
		}
		if err := checkEmptyMarker(key, o); err != nil {
			m.prepareProblem = err.Error()
		}
	}
	if _, ok := files["status"]; ok {
		data, _, err := a.get(ctx, instanceFile(id, "status"))
		if err != nil {
			return m, instanceReadError{err}
		}
		m.status = parseStatus(data)
	}
	role := m.verifiedRole()
	if role == "" {
		return m, nil
	}
	own := instanceDiskDefinitionFile(id, disk)
	ownName := fmt.Sprintf("disk%d/definition.env", disk)
	if _, ok := files[ownName]; !ok {
		a.objects[own] = object{} // the listing says so already
	}
	if _, err := a.definitionOnDisk(ctx, m, disk); err != nil {
		return m, err
	}
	m.answer, err = a.lookupKeys(ctx, own, role)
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

// diskDefinition is the lookup of one OS disk: the name it uses, and if a participating disk has a
// broken own file so the name is not known.
type diskDefinition struct {
	name    string
	unknown bool
}

// definitionOnDisk looks up the definition of one OS disk independently of the other.
func (a *account) definitionOnDisk(ctx context.Context, m machine, disk int) (diskDefinition, error) {
	var d diskDefinition
	role := m.verifiedRole()
	if role == "" || disk == 2 && !disk2Counts(m.instance, m.files) {
		return d, nil
	}
	ownKey := instanceDiskDefinitionFile(m.id, disk)
	own, _, err := readFile(ctx, a, ownKey)
	if errors.As(err, new(mistake)) {
		d.unknown = true
		return d, nil
	}
	if err != nil {
		return d, instanceReadError{err}
	}
	if own.d["DEFINITION"] != "" {
		d.name = own.d["DEFINITION"]
		return d, nil
	}
	d.name, err = roleDefinitionName(ctx, a, role)
	if errors.As(err, new(mistake)) {
		return diskDefinition{unknown: true}, nil
	}
	return d, err
}

func (a *account) definitionsOnDisks(ctx context.Context, m machine) (disk1, disk2 diskDefinition, err error) {
	disk1, err = a.definitionOnDisk(ctx, m, 1)
	if err != nil {
		return disk1, disk2, err
	}
	disk2, err = a.definitionOnDisk(ctx, m, 2)
	return disk1, disk2, err
}

// A disk with its own definition can still inherit settings from the role's template.
func (a *account) definitionNames(ctx context.Context, m machine, d1, d2 diskDefinition) ([]string, error) {
	role := m.verifiedRole()
	if role == "" {
		return []string{}, nil
	}
	shared, err := roleDefinitionName(ctx, a, role)
	if err != nil && !errors.As(err, new(mistake)) {
		return nil, err
	}
	return appendUnique([]string{}, d1.name, d2.name, shared), nil
}

func (a *account) usesDefinition(ctx context.Context, m machine, name string) (bool, error) {
	d1, d2, err := a.definitionsOnDisks(ctx, m)
	if err != nil {
		return false, err
	}
	names, err := a.definitionNames(ctx, m, d1, d2)
	return slices.Contains(names, name), err
}

// machineUsesScript says if the effective script lists on disk 1 or on disk 2 when disk 2 counts name the script.
func (a *account) machineUsesScript(ctx context.Context, m machine, script string) (bool, error) {
	role := m.verifiedRole()
	if role == "" {
		return false, nil
	}
	for disk := 1; disk <= 2; disk++ {
		if disk == 2 && !disk2Counts(m.instance, m.files) {
			continue
		}
		w, err := a.lookupKeys(ctx, instanceDiskDefinitionFile(m.id, disk), role)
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
		m.holdVersion = listedHold(entries, id)
		// Both hold and boot/disk0 can be replaced within one S3 timestamp.
		for _, key := range append(operatorMarkerKeys(), "prepare") {
			if e, ok := entryForKey(entries, instanceFile(id, key)); ok {
				m.requestVersions = append(m.requestVersions, key, e.modified.UTC().Format(time.RFC3339Nano), e.etag)
			}
		}
		machines = append(machines, m)
	}
	return machines, nil
}

func listedHold(entries []entry, id string) object {
	e, found := entryForKey(entries, instanceFile(id, "hold"))
	return object{found: found, etag: e.etag}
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

// pendingInstall is the identity in diskN/install.
func (a *account) pendingInstall(ctx context.Context, m machine, disk int) (installation, error) {
	return a.installationIn(ctx, instanceFile(m.id, installFile(disk)))
}

func (a *account) installationIn(ctx context.Context, key string) (installation, error) {
	data, _, err := a.get(ctx, key)
	if err != nil {
		return installation{}, err
	}
	return parseInstallation(key, data)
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
	member            membership
	used              any // nil when the Go utility could not verify the claim
	preparing         bool
	actionLimit       string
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
	definitionNames   []string
	disk1Settings     answer
	disk2Settings     answer
	disk2Active       bool
	disk2Attached     bool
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

// runningOSEvidence is which OS is up from the machine the operator loaded (section 8), not a preview.
type runningOSEvidence struct {
	Disk    int
	Certain bool
}

// operatorRunningOS is the single decision for implicit deploy target and wipe confirmation (sections 8 and 11).
func operatorRunningOS(m machine) runningOSEvidence {
	w := m.status.word
	statusAt := m.files["status"]
	for _, key := range []string{bootDisk0, bootDisk1, bootDisk2, "hold"} {
		if _, ok := m.files[key]; !ok {
			continue
		}
		if w == "" {
			return runningOSEvidence{}
		}
		if !statusAt.IsZero() && !m.files[key].Before(statusAt) {
			return runningOSEvidence{}
		}
	}
	if w == "" {
		if _, ok := m.files["status"]; ok {
			return runningOSEvidence{}
		}
		return runningOSEvidence{Disk: 0, Certain: true}
	}
	if w == stays {
		return runningOSEvidence{Disk: 0, Certain: true}
	}
	if w == runs {
		if _, ok := m.files[bootDisk1]; ok {
			return runningOSEvidence{}
		}
		if _, ok := m.files[bootDisk2]; ok {
			return runningOSEvidence{}
		}
		return runningOSEvidence{Disk: 0, Certain: true}
	}
	if w == starts && m.status.boot == "disk1" {
		return runningOSEvidence{Disk: 1, Certain: true}
	}
	if w == starts && m.status.boot == "disk2" {
		return runningOSEvidence{Disk: 2, Certain: true}
	}
	return runningOSEvidence{}
}

// operatorInstallWipeCautions is why setup, deploy and instance install need --yes before they wipe (sections 10–11).
func operatorInstallWipeCautions(m machine, installMask int, nextboot int) []string {
	run := operatorRunningOS(m)
	var reasons []string
	for d := 1; d <= 2; d++ {
		if installMask&(1<<(d-1)) == 0 || (run.Certain && run.Disk != d) {
			continue
		}
		verb := "may run now"
		if run.Certain && run.Disk == d {
			verb = "runs now"
		}
		reasons = append(reasons, fmt.Sprintf("disk %d %s, and the install wipes it", d, verb))
	}
	if nextboot == 0 && (!run.Certain || run.Disk != 0) {
		reasons = append(reasons, "no next boot disk is set, so after the install the machine stays in the memory OS while an OS runs now")
	}
	return reasons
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

// ownerProblem is why membership or preparation permits no action except hold.
func ownerProblem(m machine) string {
	if why := assignmentProblem(m); why != "" {
		return why
	}
	return m.prepareProblem
}

func (a *account) operatorView(ctx context.Context, m machine) (operatorView, error) {
	state, errs, warns, err := a.evaluateOperator(ctx, m)
	if err != nil {
		return operatorView{}, err
	}
	_, hold := m.files["hold"]
	v := operatorView{
		member:        m.member,
		preparing:     m.stillPreparing(),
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
		actionLimit:   cmp.Or(ownerProblem(m), prepareIdleProblem(m)),
	}
	if !m.memberUnread {
		v.used = m.member.Used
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
	v.definitionNames, err = a.definitionNames(ctx, m, v.disk1Def, v.disk2Def)
	if err != nil {
		return operatorView{}, err
	}
	v.disk1Settings = m.answer
	v.disk2Attached = disk2Attached(m.instance)
	role := m.verifiedRole()
	v.disk2Active = role != "" && disk2Counts(m.instance, m.files)
	if v.disk2Active {
		v.disk2Settings, err = a.lookupKeys(ctx, instanceDiskDefinitionFile(m.id, 2), role)
		if err != nil {
			return operatorView{}, err
		}
	}
	if m.known {
		v.errs = appendUnique(v.errs, a.blind(m))
	}
	// evaluateOperator has checked a waiting install with its own images.
	if !v.disk1Install {
		v.errs = appendUnique(v.errs, m.mistakes()...)
	}
	if v.disk2Active && !v.disk2Install {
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
	r := record{{"DISK1_DEFINITION", orNil(v.disk1Def.name)}, {"DISK2_DEFINITION", orNil(v.disk2Def.name)},
		{"DEFINITION_NAMES", v.definitionNames}}
	if detail {
		r = append(r, v.disk1Settings.fields("DISK1_")...)
		r = append(r, v.disk2Settings.fields("DISK2_")...)
	}
	return r
}

func (v operatorView) operatorFields(detail bool) record {
	r := record{
		{"MEMBERSHIP", v.member.Marker},
		{"ROLE", v.member.Role},
		{"ROLE_ID", v.member.RoleID},
		{"USED", v.used},
		{"PREPARING", v.preparing},
		{"ACTION_LIMIT", v.actionLimit},
		{"SYNC", v.sync},
		{"STATE", v.state},
		{"STATUS", v.statusWord},
		{"CURRENT_BOOT", v.currentBoot},
		{"REQUESTED_BOOT", v.requestedBoot},
		{"DISK1", v.disk1},
		{"DISK2", v.disk2},
		{"DISK2_ATTACHED", v.disk2Attached},
		{"DISK2_SETTINGS_ACTIVE", v.disk2Active},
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
