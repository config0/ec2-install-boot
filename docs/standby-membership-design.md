# Standby machines and role assignment

Design proposal for the next change. The [released boot system](two-os-disks-design.md)
still uses the group tag and has no standby pool. The decisions below describe the intended
behavior. The proposed safeguards and review cases need approval before implementation.

* [First enrollment and later boots](#first-enrollment-and-later-boots)
* [Permitted moves](#allowed-moves) and [release with the same IP](#release-and-reuse-the-same-instance)
* [Manual changes](#what-a-manual-edit-can-hide) and [quarantine](#errors-quarantine-and-replacement)
* [Open decisions](#decisions-still-needed-before-implementation) and [review findings](standby-membership-review.md)

## Decisions

**Boot never changes membership.** The memory OS and stage 1 may read who owns the machine.
Neither may create, replace, delete or repair membership on a reboot. This includes a failed
install, a switch back to disk 1, repair, resume and a return to the memory OS.
Only an explicit operator release can return an assigned machine to a pool.

An operator launches a machine with a ClickHouse reservation, then assigns it to the server role.

```text
EC2 instance i-0abc123
├── Launch tags
│   ├── ec2-install-boot-bucket = my-bucket
│   └── ec2-install-boot-pool   = unassigned/data/clickhouse
├── First enrollment records the reservation in S3
│   └── instances/i-0abc123/unassigned/data/clickhouse
├── An operator assigns the server role
│   └── instances/i-0abc123/assigned/data/clickhouse/server
├── The operator sets hold and reboots for repair
│   ├── The memory OS still sees the original EC2 pool tag
│   └── S3 still says assigned/data/clickhouse/server
└── Only after an operator releases the machine and verifies cleanup
    └── instances/i-0abc123/unassigned/data/clickhouse
```

An assigned machine can be held. An unassigned machine can be unsafe to allocate.
A reservation identifies who may use the machine. It grants no application settings,
credentials or permission to install. Never infer ownership from the current OS, an image,
a disk definition, `hold`, an SSM ping or the age of a status report.

### Names an operator can list

```text
my-bucket/
├── scripts/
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
```

Use listings for inspection. Before acting, the Go utility must check the complete instance
prefix and the referenced role. A filtered listing can hide a conflicting marker. S3 can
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
| Existing membership matches the enrollment record | Preserve it exactly. Ignore the original pool and role tags, even if changed. |
| Existing marker conflicts with the record, or markers are inconsistent | Block use. Report the conflict. Never apply launch defaults. |
| Incomplete or denied reads, wrong account, region or bucket | Stop. Report which check failed. Never treat a failed read as absence. |
| No membership on an ordinary boot or on a machine of unknown origin | Stay in memory for inspection. Never add a marker. |
| Proven new launch, valid `ec2-install-boot-pool` only | Enroll under hold at the specified reservation. |
| Proven new launch, valid `ec2-install-boot-role-id` only | Resolve exactly one role. Enroll assigned under hold pending preparation. |
| Proven new launch, both placement tags | Refuse enrollment, even if the names appear compatible. |
| Proven new launch, neither placement tag | Recommend requiring explicit `ec2-install-boot-pool=unassigned` for the global pool. See decisions below. |
| Present but empty tag, malformed value, missing scope or ambiguous role ID | Refuse enrollment. Never fall back to a broader pool. |

A launch racing ahead of enrollment must remain in memory. A retry of a completed enrollment
is a read only result. An interrupted enrollment requires reconciliation of the original operation.
On rollout, inventory existing instances and explicitly adopt each verified owner under hold.
The existing `ec2-install-boot-group-id` tag and an existing `definition.env` do not establish ownership.

### What the Go utility validates

Use one membership classifier. Evaluate the full set of raw keys before filtering by team or
choosing a candidate. A successful list must include every page. Parse paths before any cleanup
of repeated delimiters or dot segments. The current [S3 listing helper](../aws.go) can omit keys
ending in a slash. Membership checks need the raw listing including those keys.

| Assigned markers | Unassigned markers | Classification at rest |
|---|---|---|
| 0 | 0 | Missing. Stop and investigate unless enrollment is in progress. |
| 0 | 1 | Reserved. Check scope, history and readiness before offering the machine. |
| 1 | 0 | Assigned. Verify the exact role and the machine's right to use each disk. |
| 1 or more | 1 or more | Conflict. Report every key. Neither side wins. |
| 2 or more | 0 | Multiple owners. Block every assignment and OS start. |
| 0 | 2 or more | Multiple reservations. Never prefer the most specific one on the same machine. |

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
| Assigned | A named pool | Drain, isolate and release. Verify cleanup first. |
| Assigned | Different role | Refuse a direct move. Release to an authorized pool, then claim again. |
| Missing, conflicting or interrupted | Any normal operation | Refuse. Only inspection, emergency hold, controlled recovery or retirement are allowed. |
| Retired | Any live state | Refuse. Keep the retirement evidence outside ordinary instance cleanup. |

Never widen a pool implicitly. A broader pool or a different team requires explicit authority
over the source and destination and a cleanup suitable for the new owner. An unauthorized
matching request gets no machine. A narrower reservation still requires a deliberate move.

### Claim and assign

1. The Go utility verifies the pool, EC2 identity, hold, clean underlying state 2, current
   memory OS, storage and access checks. The operator confirms the exact instance, role,
   disks, definition and expected wipe. An implicit choice must show the resolved target.
2. The Go utility obtains exclusive ownership of the change and reads everything again.
   A stale plan stops. If the old owner can still act on this machine, do not proceed.
3. Under hold, the utility records the intended move, removes the exact old pool marker
   and writes the assigned marker. Read back the marker and verify the role ID and scope.
   A crash between writes is an error. The machine stays out of every pool.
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

### Release and reuse the same instance

Keep the old assignment visible until cleanup succeeds. A failed release must never advertise a
machine for allocation. An operator can reuse a fixed IP without granting the next application
access to the previous application's data.

```text
Operator releases i-0abc123 from data/clickhouse/server
├── Application owner drains traffic, jobs and cluster membership
├── Go utility reserves the change and verifies the current owner
├── Go utility requests hold, reboots and checks a fresh return to memory
├── Operator prevents old processes, requests and credentials from acting again
├── Operator isolates data and supplies trusted boot and OS volumes
├── Go utility checks the cleaned machine and retained network identity
├── Go utility removes the old assignment under hold
└── Go utility publishes the chosen reservation last and verifies it
```

* Identify the instance, network interface and address before release. Keep traffic isolated
  until the next application passes its checks. Check security groups, IAM profile, secrets,
  DNS, load balancer membership and any allowlists that trust the old IP. Detach old access
  and verify it is no longer usable, including outstanding credentials.
* Remove both disk overrides, outstanding installs, nextboot and OS boot selections under
  hold after previous writers have stopped. Retain the release evidence. Never use
  `instance forget` to repurpose a live instance.
* Account for every volume. Preserve the previous owner's data separately. Detach all old
  data disks, including `PERSISTENT`. Retire old OS disks and both sets of stage 1 artifacts
  on disk 0. For a change of trust boundary, require a trusted replacement for disk 0 and
  clean replacement OS volumes. Do not use the old guest to certify itself. Never erase
  application data automatically. Verify the new volume identities outside the guest.
* Keep the machine held through cleanup. Use trusted external preparation for disk work.
  The [held memory OS](../stage0/rootfs/usr/local/lib/ec2-install-boot/stage0.sh) skips disk
  access and [status](../report.go) can retain old image names. A fresh status and an SSM
  ping support recovery checks. Neither proves that any disk is clean.
* Confirm the exact destination, the clean boot request and the verified network identity.
  Write the pool marker only after approval of the cleanup evidence. Complete the protected
  operation before any allocator can claim the machine. An interrupted release remains blocked.

AWS documents that [root volume replacement](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/replace-root.html)
preserves the attached interfaces and addresses for supported instances. It leaves other volumes
attached, so handle them separately. Check eligibility first. Distinguish a private address or
Elastic IP from an automatically assigned public address when planning a stop or replacement.
See [EC2 addressing](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/using-instance-addressing.html).
Preserving an IP is a goal subject to verification. It never overrides a failed safety check.

### What a manual edit can hide

An operator can delete `assigned/data/clickhouse/server` and write `unassigned`. The final
listing can be identical to a legitimate release. No classifier given only that listing
can tell whether the application drained, old access ended or the disks were cleaned.

**Proposed minimum for detecting a bypass.** Keep the readable marker and an independently
protected S3 record of the authorized change. The marker remains the human view. The Go
utility must be able to corroborate the marker before trusting it. Do not turn a listing
of pool markers into a list of machines ready to claim.

* Use one stable, protected record per instance, outside the prefix erased by `forget`.
  Bind the expected bucket, account, region, instance, exact marker, role ID when applicable,
  unique ownership generation, operation ID, source, destination, phase and release evidence.
  Keep the last committed state during a pending move. Preserve prior transitions separately
  if an audit of the full journey is required. Never infer an authorized move from timestamps.
* Give enrollment and membership changes to a trusted operator path. The guest and ordinary
  bucket editors may not alter the protected record or its history. Restrict direct marker
  changes. If someone can rewrite both the marker and its proof, the guarantee ends there.
  Even an unchanged final marker cannot reveal an intervening edit reverted between reads.
* Claim the same protected key for every operation on one instance. Use conditional creation
  at enrollment and conditional updates on the expected generation thereafter. Include fresh
  content on every change. Two operators creating different assignment keys do not contend.
  Changing an empty object to another empty object does not provide a new generation.
* Every normal writer must honor an in-progress change. Stop the previous workers and verify
  their access is gone before reuse. A pending change blocks normal starts and installs even
  if someone deletes hold. Emergency hold always remains possible and invalidates an older
  plan. Give each hold a fresh token and remove it conditionally. This would change today's
  empty hold convention. Membership names stay readable and their objects can stay empty.
* Recheck the protected record and marker before and after mutations and before destructive
  actions, including inside the installer. Refuse a stale generation even when the same role
  returns. A fresh emergency hold must survive an older deployment. A timed out operator
  cannot simply steal a claim. Stop on conflicting results, failed reads or lost acknowledgments.
* S3 provides [conditional writes](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html)
  and [conditional deletes](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-deletes.html)
  for individual keys. [S3 has no atomic update across keys](https://docs.aws.amazon.com/AmazonS3/latest/userguide/Welcome.html#ConsistencyModel).
  A record, hold and membership marker cannot be changed in one transaction. A conditional
  write alone cannot prevent an earlier worker already past its last check from finishing
  disk I/O. If the old writer cannot be stopped and verified, do not reuse the machine.

### Errors, quarantine and replacement

Flag inconsistencies on the first read that observes them, before selecting an instance or
writing a request. The utility does not watch S3 between reads. A manual edit to a running
machine is detected on the next check, command or boot. Neither the CLI nor the UI should
display the machine as ready while evidence is incomplete.

Example of the proposed diagnostic for `check`, `instance list` and `instance show`

```text
i-0abc123   ERROR   conflicting membership   BLOCKED
├── instances/i-0abc123/assigned/data/clickhouse/server
├── instances/i-0abc123/unassigned/data
├── Last verified owner   data/clickhouse/server
└── Request hold and verify the last authorized change before recovery
```

The check and any refused mutation return a nonzero exit status. A fleet listing keeps
the affected instance visible. The API exposes the same error and the UI disables unsafe
actions. Validate the entire requested batch before changing any member.

Quarantine means exclude from every pool and refuse normal assignments, release, boot,
installation, resume, clear hold and ordinary reboot. The Go utility reports the instance,
conflicting paths, expected owner, failed check and recovery action on every read. Writes fail
before mutation. An explicit emergency hold or return to memory remains available. Never let
`--yes` bypass ownership checks. The CLI, API and UI must present the same decision.

* **Retry the read** when the evidence is temporarily inaccessible. Never convert access
  denied, an incomplete listing or a missing tag service into an empty pool.
* **Reconcile under hold** when a trusted record identifies the interrupted change and the
  source, destination and cleanup evidence can be verified. An authorized operator explicitly
  resumes the recorded step or restores a verified safe state. Never delete a conflicting
  marker just because it is older. Do not automatically change membership during inspection.
* **Retire or replace** when ownership cannot be established, disk 0 cannot be trusted or
  recovered, previous writers cannot be stopped, or cleanup cannot be verified. Preserve
  evidence. Require positive retirement evidence before removing membership records. An
  unknown instance in one EC2 query is insufficient. No error automatically terminates EC2.

## Decisions still needed before implementation

| Question | Recommendation | Cost |
|---|---|---|
| Who registers a new ID? | The trusted launch operation writes once. A guest can request inspection but can never enroll itself. Require an explicit pool or role. | Launch tooling must supply placement. An untagged launch waits for an operator. |
| Can a standby machine keep a preinstalled OS? | Initially allow only verified clean standby. Require fresh trusted boot and OS volumes across trust boundaries. | Slower assignment and additional volumes. A warm standby needs its own ownership and cleanup proof. |
| How much history must be provable? | Protect the committed change record, retain an independent record of every approved transition, and exclude ordinary editors from both. | Additional S3 writes, IAM separation and a recovery procedure. Unlimited write access to the evidence defeats the guarantee. |
| How should an interrupted change behave? | Hold, report and require explicit reconciliation. Use a fresh hold token and one operation per instance. | A crashed operator can leave the instance unavailable until inspected. All writers must adopt the protocol. |
| How are role IDs bound? | Keep the readable path. Bind the immutable ID to the approved assignment and to role-specific reservations in the protected record. | Role moves and renames require a managed change. |
| What replaces the group lookup? | Use the verified role definition, with explicit per-disk choices allowed only within the authorized scope. | Decide how to scope reusable definitions and defaults before moving existing machines. |

Before implementation, settle the exact protected record format, permission boundaries and
recovery permissions. Make the in-progress condition visible by listing an operation marker
alongside the current membership. Never treat the absence of that visible marker as proof.
The [review and test plan](standby-membership-review.md) explains the failure cases.
