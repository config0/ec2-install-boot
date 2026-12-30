# Standby design review and acceptance cases

**Original verdict.** Keep the five readable membership paths. Block automatic enrollment on an empty
listing and block reuse until the operator can establish ownership, stop old work and verify
cleanup.

**Decision after review.** The [agreed lifecycle](standby-membership-design.md) uses one
empty `used/<instance-id>` object to record a claim. The Go utility never clears it or
returns an assigned ID to standby. Replace the EC2 instance to change roles. Operators who
[manually reset the same ID](standby-membership-design.md#manual-reuse) erase the evidence
and assume responsibility for cleanup. The cases below are acceptance criteria, not test results.

Two independent design reviews used the same brief and the same
[released baseline](https://github.com/config0/ec2-install-boot/tree/40fc181c137e584b87634ec1bcb2bb60b3fe797a).
Opus 5.6 High and Astra 6.3 High reviewed the convention against the source.
Neither executed the scenarios. The outcomes below reflect the subsequent design decision.
The reviewers have not evaluated the revised design.

## Findings and disposition

Both reviewers found the same central problem. A valid marker states the current claim.
A hand edit can produce that marker without any of the steps that make the claim safe.

| Priority | Shortest failure | Required outcome |
|---|---|---|
| Critical | Delete all assignment objects and reboot with the old pool tag, or point the bucket tag at an empty bucket. | No membership write from either boot stage. No new reservation. Report the missing or mismatched identity. |
| Critical | Hand edit an assigned machine into an apparently clean standby. | An existing `used/<instance-id>` blocks allocation. An editor who also deletes the use marker can conceal prior use. |
| Critical | Two operators claim the same machine for different roles. Each creates a different S3 key. | Only one conditional creation of `used/<instance-id>` can win. No loser may remove the winner's hold or markers. |
| Critical | Pause an earlier deploy before it deletes hold. Set a fresh emergency hold, then allow the delayed delete. | The new hold survives. Reused empty marker contents alone cannot distinguish generations. |
| Critical | Pause an old installer after its final check. Attempt to assign the same ID while the previous process can still write. | Go refuses reassignment. A manual reset requires stopping old writers first. Rechecking S3 alone cannot stop disk I/O already started. |
| Critical | Reinstall disk 1, then boot the previous owner's disk 2, modified disk 0, or a volume labelled PERSISTENT. | No old OS can start and no previous owner's data is mounted. Retire old boot artifacts and isolate all volumes before any manual reset. |
| High | Leave either disk override, prior role credentials, instance profile or network permissions in place. | Reject disk overrides. The operator must verify access independently. A retained address cannot silently retain trust. |
| High | Read fresh held status and an SSM ping after a failed cleanup. | Treat both as progress signals only. Require operator verification of clean storage and retired access. |
| High | Delete a role and recreate the same name with a different ID. | Go must refuse changes to referenced IDs. A direct replacement under the same path can go undetected. |
| High | Run setup, resume, deploy, boot or clear hold on an invalid membership, including with explicit confirmation. | Stop before any normal mutation. Only the deliberate emergency hold and recovery paths remain available. |
| High | Forget an instance after querying the wrong AWS account or receiving no EC2 match. | Require verified retirement before deleting membership. Always retain `used/<instance-id>`. |
| Medium | Create a folder placeholder ending in a slash beside a valid marker. | Detect the malformed reserved name before filtering ordinary S3 folder objects. Show the offending key. |

### Where the reviews differed

* Opus proposed writing the destination first so a crash leaves two visible markers.
  Astra proposed removing the source first. Neither order is atomic. Prefer removing the
  source under hold after winning the conditional claim. A gap is blocked and never triggers enrollment.
  The normal procedure never intentionally publishes both membership types.
* Opus proposed putting the ID in the assignment path. Keep the owner's short path and check
  the ID independently. A path alone cannot detect a replaced role. A role reservation
  still grants no active assignment.
* Opus proposed a unique body on every marker. The claim only requires conditional
  creation of an absent key. Hold still needs separate protection against stale deletes.
  Never rely on matching ETags of identical empty objects.
* Astra allowed a global fallback at proven creation. Opus preferred explicit placement.
  Require an explicit global tag to prevent an omitted launch setting from widening access.
* Replacing all boot and OS volumes is the conservative starting point across owners.
  Do not authorize automatic disk deletion. Volume attachment time alone cannot establish
  cleanliness. A normal rollback within the same assignment is a different operation.

### Behavior at the reviewed baseline

| Existing path | Why the membership design needs a separate check |
|---|---|
| [S3 listing and metadata](https://github.com/config0/ec2-install-boot/blob/40fc181c137e584b87634ec1bcb2bb60b3fe797a/aws.go) | The guest reads the bucket and group tags. Ordinary listing can omit folder placeholders. |
| [Definition inheritance](https://github.com/config0/ec2-install-boot/blob/40fc181c137e584b87634ec1bcb2bb60b3fe797a/machine.go) and [lookup](https://github.com/config0/ec2-install-boot/blob/40fc181c137e584b87634ec1bcb2bb60b3fe797a/convention.go) | A group can resolve a default definition, and disk overrides can take precedence. A standby needs no application lookup. |
| [Operator writes and forget](https://github.com/config0/ec2-install-boot/blob/40fc181c137e584b87634ec1bcb2bb60b3fe797a/instances.go) | Complete request writes can clear hold. Forget accepts a missing EC2 instance. Neither is proof of a safe membership transition. |
| [Self show](https://github.com/config0/ec2-install-boot/blob/40fc181c137e584b87634ec1bcb2bb60b3fe797a/self_request.go) and [stage 1](https://github.com/config0/ec2-install-boot/blob/40fc181c137e584b87634ec1bcb2bb60b3fe797a/stage1/rootfs/usr/local/lib/ec2-install-boot/stage1.sh) | Stage 1 must check ownership before OS handover without loading application definitions. Preserve the hold path and surface problems through the existing Go to shell interface. |
| [Memory OS](https://github.com/config0/ec2-install-boot/blob/40fc181c137e584b87634ec1bcb2bb60b3fe797a/stage0/rootfs/usr/local/lib/ec2-install-boot/stage0.sh) and [status](https://github.com/config0/ec2-install-boot/blob/40fc181c137e584b87634ec1bcb2bb60b3fe797a/report.go) | Hold skips the disk checks. Held status can repeat previous image names. The installer configures a detected PERSISTENT volume for shared data. |
| [Current scope limits](https://github.com/config0/ec2-install-boot/blob/40fc181c137e584b87634ec1bcb2bb60b3fe797a/docs/two-os-disks-design.md#13-what-this-does-not-solve) | Current boot logic assumes one operator. Claiming a shared pool needs a new explicit rule for competing operations. |

## Decisions to verify

* Require explicit enrollment with exactly one placement tag. The operator attests to
  a trusted new launch and clean storage and access. The Go utility can reject stale
  disk settings and status but cannot inspect old credentials or prove physical cleanup.
  A pool needs a standby hold and a memory OS report of `stays` on disk 0 with no OS images
  before allocation. Direct role enrollment goes straight to preparation under hold.
* Race role deletion, reservation and assignment against one another. Only the conditional
  creator of the global `membership.lock` may proceed. Check the token and conditional
  release. A crash can leave the lock behind. No timeout allows another writer to steal
  it. Stop the old writer and inspect S3 manually before removing an abandoned lock.
* Replace `standby <token>` with an emergency `hold <token>` during allocation and
  refresh the emergency hold during a delayed delete. Require fresh tokens each time.
  Neither allocation nor a stale conditional delete may release the emergency hold.
* Check disk keys, explicitly named disk template, direct role keys, role template and
  common defaults in descending priority. Reject a role path as a template. Invalid or
  unassigned membership inherits nothing, even with a group tag and a default definition.
* For both assignment paths, verify an empty `prepare` and permanent `used/<id>`.
  Reject setup, both disks together, a `nextboot` of the other disk and a boot of a disk without `installed.json`.
  Accept one install with `nextboot` of the same disk, and boot that disk without another request.
  Install disk 1 alone on a single disk machine or disk 2 alone on a two disk machine.
  Wait for `installed.json` of the selected disk and no waiting markers. The boot stages leave `prepare` alone.
  The next request of the Go utility clears it. Then check ordinary deployment and rollback without changing membership or adding a boot state.
* In the memory OS and stage 1, test each selected disk against its own `diskN/owner`
  on disk 0. Require exactly `INSTANCE_ID=...` then `ROLE_ID=...`, each newline terminated.
  Omit the file, change either ID or append a line. Even with identical image names,
  refuse handover and recover in memory. Owner files do not authenticate modified media.
* Refuse forget for a missing, running or shutting down ID. Only an explicit EC2
  `terminated` result permits folder deletion. Preserve the use marker in every case.

## Acceptance cases

### Permutations

1. Cross pool tag and role tag classes. For each use absent, empty, malformed, well formed
   but unresolved, and valid. Add a duplicate role ID. Repeat for proven launch, existing
   registration, missing membership after enrollment and unreadable evidence. Only a verified
   launch may create membership. On reboot, ignore placement tags even if they conflict.
   A changed bucket or instance identity must fail closed.
2. For assigned and unassigned marker counts, cross zero, one and two or more.
   Test each with the use marker present, absent and unreadable. Repeat with
   malformed paths, lookalike names, a trailing slash, an invalid marker on a later list page,
   a missing role, a reused ID and a partial list failure. A valid second marker never cures
   a bad first one. Check a status-only prefix and an entirely empty prefix.
3. For each reservation depth try a matching role, sibling role, different application,
   different team, case variation, prefix collision and extra component. Rank exact matches,
   then application, team and global. Verify deterministic ties, empty pools, a known
   unready candidate, denied access and a claim lost after listing.
4. Preserve the [160 existing request inputs](../convention_test.go) and their original boot
   classifications. Cross each with the four standby scopes, assigned, absent, conflicting,
   malformed, unverified and transitioning membership. Repeat for one and two OS volumes.
   Check the boot classification, membership finding and permitted action separately.
   Include missing targets, bad definitions, corrupt status and hold over a bad request.
5. For each allowed move test a repeated request, narrower, broader and unrelated target,
   unauthorized destination and attempt to unassign. Verify ordinary repair and rollback
   preserve the use marker. An existing assignment never receives a second claim.
6. Replace the instance while retaining its IP. Verify independent enrollment by the new
   EC2 ID and retention of the old use marker after retirement and `instance forget`.

### Interruptions and manual changes

Inject a crash, timeout and lost acknowledgement at each boundary. Restart the operator and
boot the machine again. Repeated reads and reboots must make **zero membership writes**.

| Interruption | Expected safe result |
|---|---|
| Before enrollment | Stay in memory. No guest enrolls itself. Only explicit recovery can complete a pending enrollment. |
| After creating the use marker under hold, before rechecking the source | The instance is unavailable to a second operator. No install starts on the new owner's behalf. |
| After removal of the old marker, before creation of the new one | Missing membership is visible as a blocked transition. No tag fallback. |
| After the new marker, before final verification | Hold prevents OS boot. The use marker blocks any new claim. Inspect the assignment before proceeding. |
| During settings lookup, stage 1 download, just before formatting or before deleting hold | Recheck the use marker, membership and request. Stop if superseded. A newer emergency hold survives. |
| After disk 1 succeeds and disk 2 fails, or before final boot selection | Current assignment remains. No automatic standby, no unauthorized rollback and no repeat wipe of a completed disk on cleanup retry. |
| Operator manually removes only `used/<instance-id>` | An existing role without its use marker blocks use. No command or reboot recreates the missing marker automatically. |
| Operator also replaces the role with a valid pool marker | The listing alone cannot reveal prior use. Document the limit and verify the next successful claim recreates the use marker. |

Test through the CLI, API, UI, bucket check and both Go builds. Check mutation counts, exact
S3 keys, conditional conflicts, no unexpected reboot and no changes to protected disk contents.
Use fake AWS and QEMU for the boot paths. Validate fixed IP retention, identity isolation
and storage replacement on real EC2 only with separate authorization.
