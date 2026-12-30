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

// The machine page has two actions, Install and Boot. This file decides which disks they may use, and says how far
// the last request is. The CLI does not have these limits.

// diskChoice is a disk that Install or Boot offers, or why it does not.
type diskChoice struct {
	Disk    int    `json:"disk"`
	Refusal string `json:"refusal"`
	Warning string `json:"warning"`
}

type diskChoices []diskChoice

func (all diskChoices) String() string {
	var parts []string
	for _, d := range all {
		s := fmt.Sprintf("disk%d", d.Disk)
		if d.Refusal != "" {
			s = "not " + s + " (" + d.Refusal + ")"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "; ")
}

// The states of PROGRESS. Empty: the last request is complete, or there is none.
const (
	progressPending = "pending"
	progressFailed  = "failed"
	progressTimeout = "timeout"
)

// machinePreview is what the operator confirms on the machine page. All of it comes from the picture of S3, EC2 and
// SSM that the choices were checked with, and the confirmation holds only for exactly this.
type machinePreview struct {
	ID          string `json:"instance_id"`
	Name        string `json:"name"`
	Disk        int    `json:"disk"`
	Installed   string `json:"installed"` // the OS image on the disk now, unknown, or empty
	Active      bool   `json:"active"`    // Install only: the disk is the running OS
	Replacement string `json:"replacement"`
	Warning     string `json:"warning"`

	installedID string
	reportedAt  time.Time
}

func (p *machinePreview) String() string {
	return fmt.Sprintf("%q %q %d %q %q %t %q %q %s", p.ID, p.Name, p.Disk, p.Installed, p.installedID, p.Active, p.Replacement,
		p.Warning, p.reportedAt.UTC().Format(time.RFC3339Nano))
}

// replaces takes the image from the request that is going to be written.
func (p *machinePreview) replaces(req operatorRequest) {
	if req.install != 0 {
		p.Replacement = req.pairs[p.Disk-1].stage2()
	}
}

// installedNow is the OS image on one disk as the page shows it: the record of the last completed install, or what the
// memory OS reported for a disk without one. A wipe that may have started leaves the disk unknown.
func (a *account) installedNow(ctx context.Context, m machine, disk int) (image, id string, err error) {
	if filePresent(m.files, installedFile(disk)) {
		i, err := a.installationIn(ctx, instanceFile(m.id, installedFile(disk)))
		if err == nil {
			return i.stage2(), i.ID, nil
		}
		if !errors.As(err, new(mistake)) {
			return "", "", err
		}
	}
	if filePresent(m.files, installFile(disk)) {
		return diskImageUnknown, "", nil
	}
	return installedDiskImage(m, disk), "", nil
}

type machinePage struct {
	active        int    // the disk of the OS that runs, when unknown is empty. 0 is the memory OS
	unknown       string // why nobody can tell which OS runs
	progress      string
	reason        string
	goal          int
	goalUnknown   bool // S3 no longer says which disk the last request boots
	install, boot diskChoices
}

// machineAndPing reads SSM before S3. A ping is then never newer than a report that this program has not seen.
// When only SSM fails, the machine comes with the error.
func (c *call) machineAndPing(ctx context.Context, id string) (machine, map[string]ping, error) {
	pings, pingErr := c.pings(ctx, id)
	machines, err := c.look(ctx, []string{id})
	if err != nil {
		return machine{}, nil, err
	}
	if !machines[0].known {
		return machine{}, nil, errors.New(unknownInstance(id))
	}
	return machines[0], pings, pingErr
}

// activeDisk is the disk of the OS that runs. It needs a report that is newer than every request, and an answer to
// SSM after that report. An old report proves nothing.
func activeDisk(m machine, last, now time.Time) (disk int, unknown string) {
	if m.state != "running" {
		return 0, "EC2 says the machine is " + m.state
	}
	if m.status.word == "" {
		return 0, "the machine has not reported a boot"
	}
	at := m.files["status"]
	for _, key := range []string{"hold", bootDisk0, bootDisk1, bootDisk2, "disk1/install", "disk2/install"} {
		if t, ok := m.files[key]; ok && !t.Before(at) {
			return 0, "the machine has not reported since the last request"
		}
	}
	if !last.After(at) {
		return 0, "SSM has not heard from the machine since its last report"
	}
	if now.Sub(last) > workflowWatchHearTimeout {
		return 0, "SSM has not heard from the machine for 10 minutes"
	}
	switch {
	case m.status.word == stays:
		return 0, ""
	case m.status.word == starts && m.status.boot == "disk1":
		return 1, ""
	case m.status.word == starts && m.status.boot == "disk2":
		return 2, ""
	}
	return 0, "the memory OS is still working"
}

// goalErased says that the memory OS has begun to remove a request, so that boot/disk0 is no longer what the operator
// asked for. It removes nextboot first, install next, and boot/disk0 right before it selects the installed disk.
func goalErased(m machine, request workflowWatchContext) bool {
	if request.Repair || request.GoalDisk != 0 {
		return false
	}
	return m.files["status"].After(request.RequestAt) && statusReportsHandoverFailed(m.status) ||
		m.files[installedFile(1)].After(request.RequestAt) || m.files[installedFile(2)].After(request.RequestAt)
}

// standbyBootWarning is what disk 0 costs a pool machine or a new launch. The page always writes the emergency hold.
// Nobody may reboot a machine with a membership problem, so the warning then has no advice for it.
func standbyBootWarning(m machine) string {
	launch := !m.member.Used && !slices.ContainsFunc(slices.Collect(maps.Keys(m.files)), membershipName)
	if !launch && !validPool(m.member.Marker) {
		return ""
	}
	loss := "the emergency hold takes the place of a standby hold. Nobody can then enroll, reserve or assign this machine, also after a new report"
	if !launch && m.member.Problem != "" {
		return loss
	}
	return loss + ". Use aws ec2 reboot-instances --instance-ids " + m.id + " for an ordinary reboot that keeps this possible"
}

// requestProgress judges the last request as workflow watch does, from S3 and SSM only. The answer is the same after
// the page was closed and opened again.
func (p *machinePage) requestProgress(m machine, last, now time.Time) {
	if m.state != "running" || m.member.Role == "" {
		return
	}
	request, ok := inferWorkflowWatch(m.files)
	if !ok && !workflowWatchMarkerlessFallback(m) {
		return
	}
	r := evaluateWorkflowWatch(m.id, m, last, request, nil, now)
	p.goal = request.GoalDisk
	p.goalUnknown = !ok || goalErased(m, request)
	switch {
	case r.Verdict == workflowWatchDone:
		return
	case r.Verdict == workflowWatchFailed && r.TimedOut:
		p.progress, p.reason = progressTimeout, r.Reason
	case r.Verdict == workflowWatchFailed:
		p.progress, p.reason = progressFailed, r.Reason
	case !ok:
		p.progress, p.reason = progressPending, "the memory OS works, and S3 names no disk to boot"
	case !m.files["status"].After(request.RequestAt):
		p.progress, p.reason = progressPending, "the request is in S3, and the machine has not reported since"
	case m.status.word == starts:
		p.progress, p.reason = progressPending, fmt.Sprintf("%s starts, and SSM has not heard from it yet", m.status.boot)
	case operatorInstallPending(m):
		p.progress, p.reason = progressPending, "the memory OS installs"
	default:
		p.progress, p.reason = progressPending, "the memory OS works on the request"
	}
	if p.progress != progressPending && operatorInstallPending(m) && !request.Repair {
		p.reason += ". The install is still in S3 and may wipe its disk at the next boot"
	}
}

func newMachinePage(m machine, last, now time.Time) machinePage {
	var p machinePage
	p.active, p.unknown = activeDisk(m, last, now)
	p.requestProgress(m, last, now)

	busy := workflowMustBeRunning(m)
	if busy == "" && p.progress == progressPending {
		busy = "the last request is not complete"
	}
	owner := ownerProblem(m)
	second := disk2Attached(m.instance)
	for disk := 0; disk <= 2; disk++ {
		attached := ""
		if disk == 2 && !second {
			attached = "disk 2 is not attached"
		}
		boot, install := diskChoice{Disk: disk}, diskChoice{Disk: disk}
		if disk == 0 {
			boot.Refusal, boot.Warning = busy, standbyBootWarning(m)
			p.boot = append(p.boot, boot)
			continue
		}
		blocked := append(present(owner, busy, attached), "")[0]

		boot.Refusal = blocked
		if blocked == "" && !diskHasInstalledOS(m, disk) {
			boot.Refusal = fmt.Sprintf("no installed OS is known on disk %d", disk)
		} else if blocked == "" && m.stillPreparing() && !filePresent(m.files, installedFile(disk)) {
			boot.Refusal = fmt.Sprintf("disk %d has no completed install since the machine was assigned", disk)
		}
		p.boot = append(p.boot, boot)

		install.Refusal = blocked
		if blocked == "" && p.unknown != "" {
			install.Refusal = "nobody can tell which OS runs: " + p.unknown + ". Boot disk 0 first"
		} else if blocked == "" && p.active == disk {
			if second {
				install.Refusal = fmt.Sprintf("disk %d is the running OS. Install on the other disk", disk)
			} else {
				install.Warning = fmt.Sprintf("disk %d is the running OS", disk)
			}
		}
		p.install = append(p.install, install)
	}
	return p
}

func (p machinePage) fields() record {
	active := "unknown"
	if p.unknown == "" {
		active = fmt.Sprintf("disk%d", p.active)
	}
	goal := ""
	if p.progress != "" {
		goal = fmt.Sprintf("disk%d", p.goal)
		if p.goalUnknown {
			goal = "unknown"
		}
	}
	return record{{"ACTIVE", active}, {"ACTIVE_UNKNOWN", p.unknown}, {"PROGRESS", p.progress}, {"PROGRESS_REASON", p.reason},
		{"PROGRESS_GOAL", goal}, {"INSTALL_CHOICES", p.install}, {"BOOT_CHOICES", p.boot}}
}

// pageAction is Install or Boot of the machine page. The first request, without yes, is refused with the preview and
// its confirmation, and writes nothing. The second one checks everything again.
func (c *call) pageAction(ctx context.Context, action string) error {
	if c.yes && c.confirmation == "" {
		return errors.New("yes needs the confirmation of the preview")
	}
	if !c.yes && c.confirmation != "" {
		return errors.New("confirmation requires yes")
	}
	m, pings, err := c.machineAndPing(ctx, c.args[0])
	if err != nil && m.id == "" {
		return err // without SSM the running OS is unknown, and disk 0 can still boot
	}
	page := newMachinePage(m, pings[m.id].last, time.Now())
	choices := page.boot
	workflow := "boot"
	c.ask = fmt.Sprintf("the machine reboots into disk %d", c.disk)
	switch {
	case action == "install":
		choices, workflow = page.install, "deploy"
		c.installNextboot = c.disk
		c.ask = fmt.Sprintf("all data on disk %d is erased. The machine then boots disk %d. You cannot cancel after the confirmation", c.disk, c.disk)
	case c.disk == 0:
		workflow = "repair"
		c.ask = "writes hold. The machine reboots into the memory OS and stays there"
	}
	why, warning := fmt.Sprintf("disk %d is not a choice", c.disk), ""
	for _, choice := range choices {
		if choice.Disk == c.disk {
			why, warning = choice.Refusal, choice.Warning
		}
	}
	if why != "" {
		return refusal{msg: "nothing was written:\n" + m.label() + ": " + why}
	}
	c.page = &machinePreview{ID: m.id, Name: m.name, Disk: c.disk, Warning: warning, reportedAt: m.files["status"],
		Active: action == "install" && page.unknown == "" && page.active == c.disk}
	if c.disk != 0 {
		if c.page.Installed, c.page.installedID, err = c.installedNow(ctx, m, c.disk); err != nil {
			return err
		}
	}
	plan, _, err := c.startWorkflowOn(ctx, workflow, m)
	if err != nil {
		return err
	}
	c.sayWorkflowFollow(m.id, plan)
	return nil
}
