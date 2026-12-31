# Standby machines and role assignment

A pool reserves a new EC2 instance for a team, application or role. Assignment gives the
instance one permanent application role. Keeping the two decisions separate lets an operator
launch capacity early without giving an idle machine application settings or permission to install.

* [First enrollment and later boots](#first-enrollment-and-later-boots)
* [Permitted moves](#allowed-moves) and [replacement with the same IP](#replacement-and-fixed-addresses)
* [Manual changes](#what-a-manual-edit-can-hide) and [quarantine](#errors-quarantine-and-replacement)
* [First install](#first-install) and [review findings](standby-membership-review.md)

## Decisions

**Boot never changes membership.** The memory OS and stage 1 may read who owns the machine.
Neither may create, replace, delete or repair membership on a reboot. This includes a failed
install, a switch back to disk 1, repair, resume and a return to the memory OS.
The Go utility has no unassign command. An assigned instance stays with its role.

**One marker records prior use.** The first assignment claims the EC2 ID by creating
`used/<instance-id>` in S3. The empty object's name is the entire record. It means the ID
has been claimed, even if the install fails. The utility never deletes it, including during
`instance forget`. There is no separate top level `assigned/` index or event history.
The path inside `instances/<instance-id>/` still identifies the current role or pool.

An operator launches a machine with a ClickHouse reservation, then assigns it to the server role.

```text
EC2 instance i-0abc123
├── Launch tags
│   ├── ec2-install-boot-bucket = my-bucket
│   └── ec2-install-boot-pool   = unassigned/data/clickhouse
├── First enrollment records the reservation in S3
│   └── instances/i-0abc123/unassigned/data/clickhouse
├── An operator assigns the server role
│   ├── Go creates used/i-0abc123 once
│   └── Go changes membership to instances/i-0abc123/assigned/data/clickhouse/server
├── The operator sets hold and reboots for repair
│   ├── The memory OS still sees the original EC2 pool tag
│   └── S3 still says assigned/data/clickhouse/server
└── The operator needs a different role
    ├── Terraform replaces the instance and EC2 gives it a new ID
    ├── The operator enrolls the new ID separately
    └── used/i-0abc123 stays in S3
```

An assigned machine can be held. An unassigned machine can be unsafe to allocate.
A reservation identifies who may use the machine. It grants no application settings,
credentials or permission to install. Never infer ownership from the current OS, an image,
a disk definition, `hold`, an SSM ping or the age of a status report.

### Names an operator can list

```text
my-bucket/
├── scripts/
├── used/i-005
├── teams/data/.created_at
├── teams/data/clickhouse/.created_at
├── teams/data/clickhouse/server/
│   ├── definition.env
│   └── role-7b382c.id
├── teams/data/clickhouse/keeper/
│   ├── definition.env
│   └── role-8f291a.id
└── instances/
    ├── i-001/unassigned
    ├── i-002/unassigned/data
    ├── i-003/unassigned/data/clickhouse
    ├── i-004/unassigned/data/clickhouse/server
    └── i-005/
        ├── assigned/data/clickhouse/server
        ├── boot/disk1
        ├── disk1/definition.env
        ├── disk2/definition.env
        └── status
```

The five instances illustrate five alternatives. Each registered instance has exactly one
membership marker at rest. The marker is an empty object. The full key, including the final
component, identifies the membership. The instance folder stays in place for its lifetime.
The role ID must identify exactly one team, application and role in the bucket. Team and
application names need no additional IDs. The application role ID is separate from AWS IAM.

For a synchronized copy, list marker files at any depth. For S3, list the same keys directly.

```sh
find instances -type f \( -name unassigned -o -path '*/unassigned/*' -o -path '*/assigned/*' \)
aws s3 ls s3://my-bucket/instances/ --recursive
aws s3 ls s3://my-bucket/used/
```

Use listings for inspection. Before acting, the Go utility must check the complete instance
prefix, the exact `used/<instance-id>` key and the referenced role. A filtered listing can hide a conflicting marker. S3 can
contain both `unassigned` and `unassigned/data`. A local filesystem cannot represent a file
and a directory at the same path. Always validate the raw S3 keys.

### Matching a request for data/clickhouse/server

| Existing marker under one instance | Eligible scope | Priority |
|---|---|---|
| `unassigned/data/clickhouse/server` | Only this role | 1 |
| `unassigned/data/clickhouse` | Any ClickHouse role under data | 2 |
| `unassigned/data` | Any application under data | 3 |
| `unassigned` | Any team | 4 |
| `unassigned/data/clickhouse/keeper` | Different role | Never |
| `unassigned/data/postgres` | Different application | Never |
| `unassigned/database` | Different team | Never |
| `assigned/data/clickhouse/server` | Already belongs to a role | Never |

Compare whole path components, including the team. Match the most specific eligible,
verified pool first. A valid reservation outside the requested scope is an ordinary
nonmatch. A malformed or conflicting membership is an error, even when one marker matches.
Never widen a reservation because the requested role is full, unavailable or missing.

## Safeguards

### First enrollment and later boots

The operator runs `standby enroll ID --yes` once. Confirmation attests to a new, trusted
launch with clean storage and access in the intended account, region and bucket.
An empty listing looks the same after someone deletes the entire instance prefix.
A different bucket can also look empty. No boot can prove first use by looking at either
the tags or the contents of that prefix.

The launch operator verifies the account, region, instance ID and intended bucket before any write.
Protect the bucket tag and bind the instance permissions to the intended bucket and instance.
The existing boot path reads the bucket through [EC2 instance metadata](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/work-with-tags-in-IMDS.html).
The launch template must enable instance tags in metadata.

| Evidence or launch input | Result |
|---|---|
| Existing membership and use marker agree | Preserve it exactly. Ignore the original pool and role tags, even if changed. |
| Membership conflicts with the use marker or another membership | Block use. Report the conflict. Never apply launch defaults. |
| Incomplete or denied reads, wrong account, region or bucket | Stop. Report which check failed. Never treat a failed read as absence. |
| No membership on an ordinary boot or on a machine of unknown origin | Stay in memory for inspection. Never add a marker. |
| Proven new launch, valid `ec2-install-boot-pool` only | Enroll under hold at the specified reservation. |
| Proven new launch, valid `ec2-install-boot-role-id` only | Resolve exactly one role. Claim the ID in `used/` before writing the assignment under hold. |
| Proven new launch, both placement tags | Refuse enrollment, even if the names appear compatible. |
| Proven new launch, neither placement tag | Refuse enrollment. Use `ec2-install-boot-pool=unassigned` for the global pool. |
| Present but empty tag, malformed value, missing scope or ambiguous role ID | Refuse enrollment. Never fall back to a broader pool. |

A launch racing ahead of enrollment must remain in memory. Its report is then older than the
standby hold and proves nothing about it. After the Go utility has verified the new membership and the same
hold, it asks EC2 to reboot this one machine, for a pool and for a direct role. The report counts as older
when both have the same time. The preview warns the operator before confirmation. For a machine that
has already reported, a missing right to reboot stops enrollment before the utility writes the hold.
With no report the utility lets the first boot finish. If the first boot failed to report because S3
access was denied, the operator restores access and reboots through EC2 if the report is still missing.
If EC2 does not confirm a requested reboot, the enrollment stays in place.

A retry of a completed enrollment
is a read only result. An interrupted enrollment stays blocked for inspection.
No group tag or existing disk definition establishes ownership.

### Teams, applications and roles

`team create data` writes `teams/data/.created_at`, and `application create data/clickhouse` writes
`teams/data/clickhouse/.created_at`. The body is the creation time in Unix epoch seconds. It is written once
and never changed. Each command creates one resource and refuses a missing parent. Delete refuses a team with
applications and an application with roles. Nothing is deleted with its children.

Any other file directly under a team or an application is a malformed role path and an error for the whole
catalog. Machines of a role do not need the markers to boot. When roles use a path without a marker, the operator
creates the team or the application explicitly before adding to it. Reads never write a marker.

`role create data/clickhouse/server --definition shared-name` checks the definition, writes the role's
`definition.env` first and the empty role ID last, and reads both back. A role without its ID or its definition is
incomplete. Only that role is unusable, and `role create` with the same definition finishes it.
`role delete` removes the ID first. The command creates a stable role ID and writes `DEFINITION=shared-name` in `teams/data/clickhouse/server/definition.env`.
The role tag takes the ID such as `role-7b382c`, without the file suffix. The operator
can inspect IDs with `role list`, change the template with `role set ROLE --definition NAME`
and remove an unreferenced role with `role delete ROLE --yes`.

For a valid assignment the Go utility takes each setting from the first file that supplies it.

1. Explicit keys in `instances/<id>/diskN/definition.env`.
2. The shared definition explicitly named by disk N, if any.
3. Direct keys in `teams/<team>/<application>/<role>/definition.env`.
4. The role's required shared definition, here `definitions/shared-name/definition.env`.
5. Common defaults in `definitions/default/definition.env`, if present.

Each explicit name must resolve to an existing global definition. A disk may select a
different template but cannot name another role path. Unassigned, missing or invalid
membership selects no settings, including defaults. There is no group tag fallback.

### What the Go utility validates

Use one membership classifier. Evaluate the full set of raw keys before filtering by team or
choosing a candidate. A successful list must include every page. Parse paths before any cleanup
of repeated delimiters or dot segments. Use raw listings including keys ending in a slash so folder placeholders cannot hide conflicts.

| Membership under a live instance | `used/<instance-id>` absent | `used/<instance-id>` present |
|---|---|---|
| One unassigned pool | Check scope and readiness before offering the machine. | Block. The ID has already been claimed. |
| One assigned role | Block. Missing use marker. | Verify role and disk access. Never allocate again. |
| Neither | Block except during verified initial enrollment. | Block. Never infer a new machine. |
| Both, multiple owners or multiple reservations | Block. Report every conflicting key. | Block. Report every conflicting key. |

A retired ID can remain in `used/` after its instance folder is gone. The Go utility never
offers those IDs as standby. A failed read of the use marker is an error, never proof of absence.

Additional checks apply to every row in the table.

* Use canonical lowercase names and exact components. Reject empty segments, trailing slashes,
  extra depth, `.`, `..`, case aliases and an assignment shorter than team/application/role.
  Never turn an invalid path into a valid one by normalizing it.
* Reserve the membership names. A malformed marker is an error even beside a valid one.
  Unrelated stray keys retain the existing E7 warning behavior.
* Require exactly one immutable role ID per role and one canonical path per ID across the bucket.
  A team or application pool requires at least one defined descendant role. An empty S3
  folder is insufficient. Block role deletion, ID reuse or a move while referenced.
* Separate a broken install definition from invalid ownership. Missing or invalid images block
  installation. Preserve ordinary boot of a verified same-owner OS when only image settings
  are broken. Stage 1 must never need to load application settings or contact a registry.
* Unassigned machines inherit no application settings. For assigned machines preserve independent
  disk choices within the role. Reject a disk override that would select another owner's settings.
  No fallback to the old group tag or a different application's defaults.
* Rank only verified candidates. Within one eligible scope, use instance ID for deterministic
  ordering. Recheck the selected instance after claiming it. No fleet scan grants a claim.

### Interaction with the 13 boot states

Keep [the existing request classifier](two-os-disks-design.md#2-the-13-valid-states). Run the
membership check separately. Show both results, including errors underneath hold.

| Boot state | Verified assigned machine | Unassigned machine |
|---|---|---|
| 1, hold | Memory OS for repair or preparation. Preserve membership. | Only a clean held machine may become ready. Inspect the hidden request. |
| 2, memory OS without hold | Allow memory OS. | Stay in memory and flag missing hold. Exclude from allocation. |
| 3 or 4, boot an installed OS | Require an installed OS belonging to the current assignment. | Block and stay in memory. |
| 5 through 7, install disk 1 | Apply disk 1 checks and validate any selected destination. | Block before any wipe. |
| 8 through 10, install disk 2 | Also require disk 2 and verify the destination. | Block before any wipe. |
| 11 through 13, install both | Preflight both disks before the first write. | Block before any wipe. |
| 0, invalid request | Report errors. No installation or OS handover. | Same, and exclude from allocation. |

With one OS disk, only 1, 2, 3, 5 and 6 apply. Preparation temporarily limits the
operations allowed within those states. It adds no boot state.

### Readiness

`standby list` includes unregistered, invalid and assigned IDs alongside the pool.
The Go utility reports why a machine cannot be used. Only a running EC2 instance in the
intended bucket with one valid pool, no use marker and a standby hold can be ready.
Under hold the request must be state 2 with no install, nextboot, `installed.json`, preparation or local
definition overrides. Enrollment can precede the first report. Reservation and assignment
from a pool must wait for the memory OS to report `stays` on `disk0` with both images blank.
The report must be newer than the hold. Enrollment reboots a machine that reported earlier, and the
machine is not ready before the new report. Install and Boot of a direct assignment wait for it too.

The operator verifies storage, credentials and network access independently. A memory OS
under hold skips disk access. Neither a blank report nor SSM contact proves clean volumes.

Missing, conflicting, unverified or changing membership blocks all ordinary boots and installs
irrespective of request state. Hold and emergency return to the memory OS remain available.
A boot that cannot read S3 keeps the existing safe retry and recovery behavior. Reporting an error
never grants permission to delete a marker. The utility cannot stop an already running OS just by
discovering a conflict in S3.

## Lifecycle

### Allowed moves

| From | To | Required action |
|---|---|---|
| Proven new launch | One explicitly named pool or role | Enroll under hold. A direct role assignment still requires preparation. |
| Verified standby | Matching role | Claim once. Verify the target and install before serving traffic. |
| Verified standby | Another pool | Explicitly reserve again. Require authority for both scopes. |
| Assigned | Same assignment | Reboot, repair, resume, deploy or roll back. Keep the marker and its role ID. |
| Assigned | A pool or a different role | Refuse. Replace the instance for the new role. |
| Missing, conflicting or interrupted | Any normal operation | Refuse. Only inspection, emergency hold, controlled recovery or retirement are allowed. |
| Retired | Any live state | Refuse. Leave the old ID in `used/`. |

Never widen a pool implicitly. A broader pool or a different team requires explicit authority
over the source and destination and a cleanup suitable for the new owner. An unauthorized
matching request gets no machine. A narrower reservation still requires a deliberate move.

### Competing writers and holds

Role and standby changes share one bucket wide `membership.lock`. The Go utility creates
the lock only if absent, reads back its unique token and releases it only with a matching
ETag. No writer steals a lock based on age. After a crash, stop competing work and verify
the previous writer has stopped. Inspect the lock, role files, membership, use marker,
preparation and hold before manually removing an abandoned lock. Removing the lock does
not complete or undo any of the separate S3 writes.

Each new hold has a fresh token. Enrollment creates `standby <token>` in
`instances/<id>/hold`. Emergency hold writes `hold <token>`. Both keep the memory OS
in control. Allocation refuses an emergency hold and never clears any hold. A delayed
writer must use the original ETag when removing a hold so a newer hold survives.

### Claim and assign

1. Use `standby reserve ID POOL --yes` to move a ready machine between pools.
   `POOL` starts with `unassigned` and has zero to three more components.
   Use `standby assign ROLE [--id ID] [--yes]` to claim a matching machine.
   Without an ID the Go utility ranks ready matches by scope and then instance ID.
   Pin the displayed ID when confirming a specific choice. The UI always does so.
2. The operator confirms authority, clean storage and access for both scopes. The Go
   utility checks the role ID and shared definition before assignment. Direct enrollment
   with a role ID bypasses the pool and uses the same permanent claim.
3. The Go utility creates empty `used/<id>` only if absent. Only the successful creator
   may continue. The lock serializes cooperating writers while the use marker outlives
   the lock and every failed install. A reservation change alone creates no claim.
4. Under hold the Go utility rechecks the source and target, conditionally removes the
   old pool marker if present, creates empty `instances/<id>/prepare` for an assignment
   and writes the new membership. It verifies the result and retains hold. Neither
   assignment from a pool nor reservation installs or reboots. Inspect an interrupted change
   under hold. Never delete the use marker to retry.

### First install

The temporary `prepare` marker says that no install of the new owner is complete yet. One request
installs one disk and boots it. Until then nothing else can boot, because an OS that is already on a disk
belongs to nobody the Go utility knows.

| Attached OS disks | First install and boot | First install that stays in memory |
|---|---|---|
| Disk 1 | `workflow deploy ID --disk 1` uses state 6. | `instance install ID --disk 1 --reboot` uses state 5. |
| Disks 1 and 2 | Choose one disk. For disk 2 `workflow deploy ID --disk 2` uses state 10. | For disk 2 `instance install ID --disk 2 --reboot` uses state 8. |

Under `prepare` an install of both disks, a `nextboot` of the other disk and a boot of a disk without
`diskN/installed.json` are invalid. The Go utility refuses to write them, and both boot stages stop on them.

The Go utility verifies the install request under hold before releasing the matching hold. The memory OS
installs the disk, writes `diskN/installed.json` and selects the disk. The boot stages accept states 3 and 4
under `prepare` only when that file is there. They have no right to change membership, so they leave
`prepare` alone. The Go utility removes it with its next request for the machine. A failed install leaves the
ID claimed and `prepare` in place. After preparation the ordinary 13 states apply, including deployment to the
other attached disk and rollback to an installed OS.

An image name alone cannot distinguish two roles using the same base image. The memory OS
records the owner beside each installed image on disk 0 in `disk1/owner` or `disk2/owner`.
Each file contains exactly two lines with a final newline.

```text
INSTANCE_ID=i-0abc123
ROLE_ID=role-7b382c
```

The memory OS and stage 1 each compare the selected disk's owner file with the current
instance and verified role ID before handing over. Missing, malformed or mismatched
ownership blocks the installed OS and leaves recovery in the memory OS. Installing one
disk never authorizes the other.

### Replacement and fixed addresses

**Replace the EC2 instance to change its role.** Drain the old application and keep the old
`used/<instance-id>` marker. Reuse the Terraform configuration and review the plan for an
actual instance replacement. An unchanged apply can leave the existing instance running.
Terraform supports [planning an explicit replacement with `-replace`](https://developer.hashicorp.com/terraform/cli/commands/plan).
Enroll the new EC2 instance ID independently with clean storage and the intended access.

Plan the network change separately. Reassociate a retained [Elastic IP](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/elastic-ip-addresses-eip.html)
or move a secondary private IPv4 address where supported. If the configuration specifies a
primary private IPv4 address, verify that it will be available in the same subnet at launch.
An [automatically assigned public IPv4 address](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/using-instance-addressing.html)
returns to AWS on termination. Verify the address, security groups and application before
routing traffic. Replacing only the root volume keeps the old instance ID and its use marker.

### Manual reuse

The Go utility has no release, reset or force option. Replace the instance for another
role. An intentional reset outside the utility destroys the only record of prior use
and falls outside the new launch guarantee. The operator would have to isolate traffic,
stop all previous writers and installers, revoke access and verify trusted disk 0,
clean OS disks and detached old data volumes including `PERSISTENT`. Editing S3 cannot
stop an active wipe, clean a volume or revoke credentials. Never attest to a new launch
on the strength of an empty prefix.

### What a manual edit can hide

Replacing a role with a pool marker while `used/<instance-id>` exists is detectable.
Removing the use marker while the role remains is also detectable. If someone changes both
consistently, the Go utility cannot distinguish a reset from a fresh reservation. A direct
change from one valid role path to another can also go undetected. The single marker records
no previous role, timestamps or sequence of events. Restrict direct S3 writes accordingly.
Boot stages may read the marker but must never create, repair or delete it.

### Errors, quarantine and replacement

Flag inconsistencies on the first read that observes them, before selecting an instance or
writing a request. The utility does not watch S3 between reads. A visible inconsistency is reported
on the next check, command or boot. Neither the CLI nor the UI should
display the machine as ready while evidence is incomplete.

Example of a conflict an operator must investigate

```text
i-0abc123   ERROR   conflicting membership   BLOCKED
├── instances/i-0abc123/assigned/data/clickhouse/server
├── instances/i-0abc123/unassigned/data
├── used/i-0abc123
└── Keep the machine held and verify ownership before recovery
```

The check and any refused mutation return a nonzero exit status. A fleet listing keeps
the affected instance visible. The API exposes the same error and the UI disables unsafe
actions. Validate the entire requested batch before changing any member.

Quarantine means exclude from every pool and refuse normal assignments, boot,
installation, resume, clear hold and ordinary reboot. The Go utility reports the instance,
conflicting paths, failed check and recovery action on every read. Writes fail
before mutation. An explicit emergency hold or return to memory remains available. Never let
`--yes` bypass ownership checks. The CLI, API and UI must present the same decision.

* **Retry the read** when the evidence is temporarily inaccessible. Never convert access
  denied, an incomplete listing or a missing tag service into an empty pool.
* **Inspect under hold** after an interrupted claim. Verify the intended role and actual
  machine independently. Never choose a marker by age or automatically clear `used/`.
* **Retire or replace** when ownership cannot be established, disk 0 cannot be trusted or
  recovered, previous writers cannot be stopped, or cleanup cannot be verified. Preserve
  evidence. `instance forget` may delete the instance folder only when EC2 explicitly
  reports `terminated`. A missing result or `shutting-down` is insufficient. The Go utility
  never terminates EC2 and never removes `used/<id>`.

The [review and acceptance cases](standby-membership-review.md) explain the failure scenarios.
