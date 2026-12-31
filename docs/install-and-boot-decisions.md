# Install and Boot decisions

**Status: implemented.** The [operator guide](../README.md) says how to use it. The
[disk design](two-os-disks-design.md) and [membership design](standby-membership-design.md) have the file contract.
[Answers to the open questions](#answers-to-the-open-questions) are at the end.

## Two actions on one machine

The operator makes one explicit decision at a time. The UI follows progress automatically.
The Go utility enforces the S3 contract. The local UI uses the Go utility. S3 remains the
only control store. No database, new agent or mandatory API service is needed.

```text
Teams
└── Data
    └── ClickHouse
        └── Keeper                  Show only Keeper machines on the right

keeper-01      i-example
Running        Rocky Linux 10   Disk 1 · Blue
Next boot      Disk 2 · Green                    Only when it differs or a request is pending
Installation   Verified

          [ Install ]   [ Boot ]

v Details                                        Closed until the operator opens it
    Disk 0   Memory OS                           Purple
  > Disk 1   Rocky Linux 10                      Blue. The arrow marks the disk that runs
    Disk 2   Ubuntu 24.04                        Green
```

The disk display is read only. Show the installed OS separately from a pending request.
A definition edit cannot change what the UI says is installed. An unknown installation
stays unknown. A mismatched installation is never shown as the running OS. The color belongs to the
disk number and never means that a disk runs. A single OS disk is blue. Stage reports, logs, settings
and S3 files are not on the machine page. The CLI and the S3 map have them.

Remove Advice, Check, Watch, Repair, Resume, Setup, Deploy, Boot now, Reboot, Change
definition and Change disk settings from the machine controls. There is no separate
Recovery or Refresh button. No bulk operations. Keep advanced operations in the CLI.

## Install

The operator selects a target disk, selects an OS from the shared definitions and confirms
one destructive operation. The UI never preselects a disk, even when only one is eligible.
The destination after installation is always the selected disk. There is no second boot
choice, separate save action or independent image editor on the machine.

| Attached OS disks | Currently running | Permitted UI install target |
| --- | --- | --- |
| 1 and 2 | Disk 1 | Disk 2 only |
| 1 and 2 | Disk 2 | Disk 1 only |
| 1 and 2 | Disk 0 in memory | Either disk, one per install |
| 1 only | Disk 0 or disk 1 | Disk 1 only |

The running OS determines the rule, regardless of the next boot request. Disk 0 and
persistent data are never install targets. The UI alternates disks during normal operation.
The CLI retains its explicit target and boot choices and existing safety checks.

Show the instance identity, target disk, current OS and chosen replacement before confirming.
Warn again when the sole OS disk is active. For example,

```text
keeper-01   i-example
Disk 1      Rocky Linux 10  →  Ubuntu 24.04

WARNING   Disk 1 is the running OS.
All data on disk 1 will be permanently erased.
After installation the machine will boot disk 1.
You cannot cancel after confirmation.

[ Cancel ]    [ Erase disk 1, install Ubuntu 24.04 and reboot ]
```

Before confirmation, cancelling writes nothing. After confirmation the UI offers no
cancellation or competing machine action. Closing a browser does not withdraw an S3 request.
The Go utility requests the reboot. The memory OS performs the install and selects the
newly installed disk for boot. The UI follows the outcome through verification.

An interrupted request, a refused reboot or a timeout does not prove the install was
cancelled. Show outstanding S3 requests and failures clearly. A queued wipe may still run
on a later reboot. Never promise recovery of erased data. The existing emergency `hold`
rule still takes precedence in the boot stages.

## Boot

The operator selects an available destination and confirms. Boot never installs an OS.

* **Disk 0** shows Hold checked. The Go utility writes `hold` to S3 before requesting a
  reboot. If GRUB starts stage 1, stage 1 reads the hold, selects disk 0 and reboots.
  The memory OS stays in RAM and skips installation. Confirm the destination with a fresh
  memory OS report and SSM evidence. Do not count reboots. On a standby machine this emergency hold ends its
  eligibility, so the dialog says so first and names the EC2 reboot that keeps the standby hold.
* **Disk 1 or 2** starts the selected installed OS. The Go utility handles leaving hold
  as part of the boot request. Verify the selected installation through SSM.

There is no automatic rollback or record of the last known working OS. An operator can
boot an intact other disk or reinstall a retained image from the registry. Reinstalling
an OS cannot restore local data. A digest identifies an image but cannot keep it available.

## What was installed

A shared definition describes the intended OS. An installation record belongs to one
instance and one disk. A fresh UUID distinguishes two installs of the same image.

```text
Go utility
├── Writes the install request for the selected disk in S3
│   ├── Installation UUID
│   ├── Image reference including the tag
│   └── Resolved image digest
Memory OS
├── Installs the selected image and writes the same identity to the new root filesystem
└── On success, preserves the completed record in S3 and retires the pending request
Go utility after boot
└── Uses SSM to read the running OS record and compares it with the expected disk record
```

| Result | Meaning |
| --- | --- |
| Verified | The running OS reports the expected installation UUID and image identity. |
| Mismatch | The running OS reports a different installation. |
| Unverified | SSM or the record is unavailable, or the evidence is insufficient. |

Stage 1 handoff or an online SSM agent alone cannot identify the running installation.
A match establishes installation identity. Application health requires its own checks.
Do not persist a verification history or use a historical timestamp to choose a wipe target.

## Administration is separate

```text
Teams                                      Add team
└── data                                   Add application
    └── clickhouse                         Add role
        └── keeper                         Assign a machine through existing membership rules

Definitions                                Create or edit a shared definition
└── rocky-10                               Reusable across teams, applications and roles
```

Create exactly one resource at a time. The selected parent determines where the child
goes. The UI offers no parent picker or combined creation wizard. The Go utility rejects
missing parents even when called directly. Boot and install never create membership.

| Resource | Required before creation | Required before deletion |
| --- | --- | --- |
| Team | Explicit name | No applications |
| Application | Existing team and explicit name | No roles |
| Role | Existing application, role name and valid shared definition | No machine or reservation references it |
| Definition | Can exist independently of any role | No remaining references |

No cascading deletes. Show the scope of shared definition or role default changes before
confirmation. Manage shared settings through the Go utility in the administration view.

```text
teams/
└── data/
    ├── .created_at
    └── clickhouse/
        ├── .created_at
        └── keeper/
            ├── role-<id>.id
            └── definition.env
```

Each team and application marker contains its creation time in Unix epoch seconds.
Write it once. Keep it when children are added or removed. Remove it only when deleting
the empty resource. Roles keep their unique IDs.

Collect and validate every required role field before writing. The Go utility must verify
the complete role before reporting success. A partial role must never be usable as a
complete role. S3 writes to separate keys can fail independently.

## Answers to the open questions

1. **Active disk evidence.** A disk is active only when the last report is newer than every request and SSM has heard
   from the machine after that report, within the last 10 minutes. Otherwise the active disk is unknown, with the reason,
   and Install is refused. Boot is still possible, so the operator can boot disk 0 and then install. The Go utility reads
   the machine again on the confirmation and refuses an outdated choice before it writes, also for disk 0. The operator
   confirms the facts of that reading: the current OS, the active disk and the new OS never come from the older page.
2. **Installation identity.** One JSON object with the UUID, both image references and both digests. It is the body of
   `diskN/install`, then `/etc/ec2-install-boot.json` and `diskN/installed.json`. The Go utility looks up the digests when
   it writes the request, and the memory OS installs by digest. A tag that moves later changes nothing, and neither does a
   definition that loses its images. The live scripts and other settings must still be valid.
3. **Interrupted operations.** Writing `diskN/install` is the commit point, and it is written last. An install is complete
   when `diskN/installed.json` is there and the request is gone. In between, the next boot starts the same install again.
   The progress comes from S3 and SSM each time, so it is the same after the page was closed: pending, failed after a
   newer report that ends elsewhere, timeout after 10 minutes without news or 15 minutes for one install. Another action is offered
   after a failure or a timeout, and the page says when an install may still wipe its disk. The memory OS removes the old
   boot file before it writes the new one. In between, and after a failure there, the page says that the destination is unknown.
4. **Complete roles.** Definition first, role ID last, then read back. A role without its ID or definition is a problem of that
   role alone. The same `role create` finishes it. Deleting removes the ID first.
5. **Parent markers.** Existing role paths without markers go on working. The lists show such a team or application as not
   created, and the operator creates it once, explicitly, before adding to it.
