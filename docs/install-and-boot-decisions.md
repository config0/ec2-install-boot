# Install and Boot decisions

**Status: proposed behavior for review.** No implementation is part of this change.
The [operator guide](../README.md), [disk design](two-os-disks-design.md) and
[membership design](standby-membership-design.md) describe the current system.

## Two actions on one machine

The operator makes one explicit decision at a time. The UI follows progress automatically.
The Go utility enforces the S3 contract. The local UI uses the Go utility. S3 remains the
only control store. No database, new agent or mandatory API service is needed.

```text
Teams
└── Data
    └── ClickHouse
        └── Keeper                  Show only Keeper machines on the right

keeper-01                       [ Install ]  [ Boot ]
Disk 0   Memory OS
Disk 1   Rocky Linux 10   Blue    Active
Disk 2   Ubuntu 24.04     Green   Installed
```

The disk display is read only. Show the installed OS separately from a pending request.
A definition edit cannot change what the UI says is installed. An unknown installation
stays unknown. Color reinforces the disk number and active label. A single OS disk is blue.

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
  memory OS report and SSM evidence. Do not count reboots.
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

## Questions for adversarial review

1. **Active disk evidence.** What evidence is fresh enough to enable Install? If the
   active disk changes before confirmation, how should the Go utility reject an outdated
   choice? Unknown state must never be mistaken for a confirmed memory OS boot.
2. **Installation identity.** Agree on JSON or environment file format, the path inside
   the OS and the S3 completion key. Candidate paths are `/etc/ec2-install-boot.json` and
   `instances/<id>/diskN/installed.json`. How should the request pin the stage 1 and
   stage 2 image pair if a tag changes between confirmation and installation?
3. **Interrupted operations.** Define the commit point and retry behavior. How does the
   operator distinguish a pending wipe, a failed install and a completed install awaiting
   verification after reopening the UI? When can another action safely be offered?
4. **Complete roles.** Should the Go utility verify the definition first and publish
   the role ID last, or use a single object? How should a retry handle a partial write
   without exposing an incomplete role or blocking unrelated machines?
5. **Parent markers.** How should the Go utility handle a bucket containing existing
   role paths without parent timestamps? Do not silently create parents during role creation.

Review normal operator paths, including failure and recovery. Check that an install on
disk 2 leaves disk 1 and shared data intact, that a reinstall gets a new UUID and that a
changed definition cannot relabel a running OS. No live AWS resources are needed for review.
