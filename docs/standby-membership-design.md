# Standby machines and role assignment

Design proposal for the next change. The [released boot system](two-os-disks-design.md)
still uses the group tag and has no standby pool. The decisions below describe the intended
behavior. The proposed safeguards and review cases need approval before implementation.

* [First enrollment and later boots](#first-enrollment-and-later-boots)
* [Permitted moves](#allowed-moves) and [replacement with the same IP](#replacement-and-fixed-addresses)
* [Manual changes](#what-a-manual-edit-can-hide) and [quarantine](#errors-quarantine-and-replacement)
* [Open decisions](#decisions-still-needed-before-implementation) and [review findings](standby-membership-review.md)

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

## Proposed safeguards

### First enrollment and later boots

The launch operator or provisioning job records membership once for the new ID returned by EC2.
This is a proposed change to the earlier idea of letting the memory OS register itself.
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
| Proven new launch, neither placement tag | Recommend requiring explicit `ec2-install-boot-pool=unassigned` for the global pool. See decisions below. |
| Present but empty tag, malformed value, missing scope or ambiguous role ID | Refuse enrollment. Never fall back to a broader pool. |

A launch racing ahead of enrollment must remain in memory. A retry of a completed enrollment
is a read only result. An interrupted enrollment stays blocked for inspection.
On rollout, inventory existing instances and explicitly adopt each verified owner under hold.
The existing `ec2-install-boot-group-id` tag and an existing `definition.env` do not establish ownership.

### What the Go utility validates

Use one membership classifier. Evaluate the full set of raw keys before filtering by team or
choosing a candidate. A successful list must include every page. Parse paths before any cleanup
of repeated delimiters or dot segments. The current [S3 listing helper](../aws.go) can omit keys
ending in a slash. Membership checks need the raw listing including those keys.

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

With one OS disk, only 1, 2, 3, 5 and 6 apply. A held standby must have a clean underlying
state 2, no install or nextboot, no leftover application overrides, and verified clean storage
and access. A stale installed image, a pending install under hold, or missing evidence disqualifies it.

Missing, conflicting, unverified or changing membership blocks all ordinary boots and installs
irrespective of request state. Hold and emergency return to the memory OS remain available.
A boot that cannot read S3 keeps the existing safe retry and recovery behavior. Reporting an error
never grants permission to delete a marker. The utility cannot stop an already running OS just by
discovering a conflict in S3.

## Proposed lifecycle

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

### Claim and assign

1. The Go utility verifies the pool, EC2 identity, hold, clean underlying state 2, current
   memory OS, storage and access checks. The operator confirms the exact instance, role,
   disks, definition and expected wipe. An implicit choice must show the resolved target.
2. The Go utility creates the empty `used/<instance-id>` object with
   [`If-None-Match: *`](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html).
   Every contender uses the same key, even for different roles or direct assignment at launch.
   Only the successful creator may proceed. On conflict or uncertain success, stop. Never
   delete the marker or another operator's hold. A listing alone cannot reserve an ID.
3. Under hold, the winner rechecks the source and role, removes the exact reservation if
   present, writes the assigned membership and verifies the result. The marker and membership
   are [separate S3 writes](https://docs.aws.amazon.com/AmazonS3/latest/userguide/Welcome.html#ConsistencyModel).
   Until they agree, all other callers must block use. A failed claim sequence leaves the ID
   unavailable. Never retry by removing `used/<instance-id>` automatically.
4. Prepare a fresh request for a verified clean disk with no next boot. Validate settings
   and the complete request under hold. The memory OS cannot install while held.
5. Once the assignment is committed, verify the request and remove only the hold belonging
   to this operation. Read back before reboot. The memory OS installs using state 5 or 8
   and stays in memory. Record the verified image and owning assignment for that disk.
6. The operator verifies completion and explicitly selects the installed disk. Check the
   running OS and application before routing traffic. A failed install remains assigned
   and unavailable for another claim. Recover under hold. Never reapply the launch tags.

The separate install and boot steps apply to this proposed first assignment. They do not
change ordinary blue and green deployment within a verified assignment. Only disks prepared
for the current ownership period can be selected, including for rollback. An image name
alone cannot prove ownership when two applications use the same base image.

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

**Reusing an EC2 ID is discouraged.** The Go utility provides no reset, release or force
option. If an operator deliberately keeps the old ID, the operator takes responsibility
for cleanup and for erasing the only evidence of prior use.

1. Isolate the instance from traffic, stop old jobs and installers, and suspend competing
   operators and automation. Keep the instance under `hold`. Revoke old credentials,
   IAM access and network permissions. Verify that no previous writer can still act.
2. Protect the previous owner's data. Detach old data volumes including `PERSISTENT`.
   Verify trusted boot media on disk 0 and clean OS volumes for both slots where present.
   A held memory OS skips disk access. Neither SSM contact nor a fresh status proves cleanup.
3. Under hold, manually clear the previous role membership, disk overrides, install requests,
   nextboot markers and OS selections. Verify the bucket and instance ID. Keep the instance
   isolated while membership is incomplete.
4. Only after cleanup, remove the exact use marker with the AWS CLI. For example, for
   instance `i-0abc123` in `my-bucket` run

   ```sh
   aws s3 rm s3://my-bucket/used/i-0abc123
   ```

5. Manually establish one valid reservation under hold and verify it before allowing a new
   assignment. The next successful claim recreates the use marker. Deleting the marker
   alone neither enrolls the machine nor changes its role.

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

Example of the proposed diagnostic for `check`, `instance list` and `instance show`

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
  evidence. Require positive retirement evidence before removing membership records. An
  unknown instance in one EC2 query is insufficient. No error automatically terminates EC2.

## Decisions still needed before implementation

| Question | Recommendation | Cost |
|---|---|---|
| Who registers a new ID? | The trusted launch operation writes once. A guest can request inspection but can never enroll itself. Require an explicit pool or role. | Launch tooling must supply placement. An untagged launch waits for an operator. |
| Can a standby machine keep a preinstalled OS? | Initially allow only verified clean standby. Require fresh trusted boot and OS volumes across trust boundaries. | Slower assignment and additional volumes. A warm standby needs its own ownership and cleanup proof. |
| How should a new hold survive a delayed writer? | Verify a fresh hold token before removing hold. | All writers would need to adopt the change to today's empty hold convention. |
| How are role IDs bound? | Keep the readable path and refuse changes to a referenced role ID. | Direct S3 edits that replace a role with the same name can escape detection. |
| What replaces the group lookup? | Use the verified role definition, with explicit per-disk choices allowed only within the authorized scope. | Decide how to scope reusable definitions and defaults before moving existing machines. |

The [review and test plan](standby-membership-review.md) explains the failure cases.
