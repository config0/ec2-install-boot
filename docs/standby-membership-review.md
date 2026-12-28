# Standby design review and acceptance cases

**Verdict.** Keep the five readable membership paths. Block automatic enrollment on an empty
listing and block reuse until the operator can establish ownership, stop old work and verify
cleanup. The [proposed lifecycle](standby-membership-design.md) incorporates the recommendations.
No standby code or tests have shipped.

Two independent design reviews used the same brief and the same
[released baseline](https://github.com/config0/ec2-install-boot/tree/40fc181c137e584b87634ec1bcb2bb60b3fe797a).
Opus 5.6 High and Astra 6.3 High reviewed the convention against the source.
Neither executed the scenarios. The cases below are acceptance criteria for future implementation.

## Findings and disposition

Both reviewers found the same central problem. A valid marker states the current claim.
A hand edit can produce that marker without any of the steps that make the claim safe.

| Priority | Shortest failure | Required outcome |
|---|---|---|
| Critical | Delete all assignment objects and reboot with the old pool tag, or point the bucket tag at an empty bucket. | No membership write from either boot stage. No new reservation. Report the missing or mismatched identity. |
| Critical | Hand edit an assigned machine into an apparently clean standby. | Mismatch with the protected record blocks allocation. If the editor also controls that evidence, report the limit of the trust model. |
| Critical | Two operators claim the same machine for different roles. Each creates a different S3 key. | One shared conditional claim admits at most one operator. No loser may remove the winner's hold or markers. |
| Critical | Pause an earlier deploy before it deletes hold. Start release, then allow the delayed delete. | The new hold survives. Reused empty marker contents alone cannot distinguish generations. |
| Critical | Pause an old installer after its final check. Release, then attempt reassignment while the previous process can still write. | Block reuse until old writers are stopped. Rechecking S3 alone cannot stop disk I/O already started. |
| Critical | Reinstall disk 1, then boot the previous owner's disk 2, modified disk 0, or a volume labelled PERSISTENT. | No old OS can start and no previous owner's data is mounted. Retire old boot artifacts and isolate all volumes before release. |
| High | Leave either disk override, prior role credentials, instance profile or network permissions in place. | Reject readiness. Old settings cannot override a new role. A retained address cannot silently retain trust. |
| High | Read fresh held status and an SSM ping after a failed cleanup. | Treat both as progress signals only. Require independent evidence for clean storage and retired access. |
| High | Delete a role and recreate the same name with a different ID. | Reject the changed identity, including role-specific reservations. Never follow a reused path silently. |
| High | Run setup, resume, deploy, boot or clear hold on an invalid membership, including with explicit confirmation. | Stop before any normal mutation. Only the deliberate emergency hold and recovery paths remain available. |
| High | Forget an instance after querying the wrong AWS account or receiving no EC2 match. | Require verified retirement before deleting membership. Preserve the protected record. |
| Medium | Create a folder placeholder ending in a slash beside a valid marker. | Detect the malformed reserved name before filtering ordinary S3 folder objects. Show the offending key. |

### Where the reviews differed

* Opus proposed writing the destination first so a crash leaves two visible markers.
  Astra proposed removing the source first. Neither order is atomic. Prefer removing the
  source under a protected operation and hold. A gap is blocked and never triggers enrollment.
  The normal procedure never intentionally publishes both membership types.
* Opus proposed putting the ID in the assignment path. Keep the owner's short path and check
  the ID independently. A path alone cannot detect a replaced role. A role reservation
  still grants no active assignment.
* Opus proposed a unique body on every marker. Prefer keeping membership markers empty
  and putting fresh operation identities in a protected record. Hold needs its own
  conditional release. Never rely on matching ETags of identical empty objects.
* Astra allowed a global fallback at proven creation. Opus preferred explicit placement.
  Recommend an explicit global tag to prevent an omitted launch setting from widening access.
* Replacing all boot and OS volumes is the conservative starting point across owners.
  Do not authorize automatic disk deletion. Volume attachment time alone cannot establish
  cleanliness. A normal rollback within the same assignment is a different operation.

### Existing behavior checked against source

| Existing path | Why the membership design needs a separate check |
|---|---|
| [S3 listing and metadata](../aws.go) | The guest reads the bucket and group tags. Ordinary listing can omit folder placeholders. |
| [Definition inheritance](../machine.go) and [lookup](../convention.go) | A group can resolve a default definition, and disk overrides can take precedence. A standby needs no application lookup. |
| [Operator writes and forget](../instances.go) | Complete request writes can clear hold. Forget accepts a missing EC2 instance. Neither is proof of a safe membership transition. |
| [Self show](../self_request.go) and [stage 1](../stage1/rootfs/usr/local/lib/ec2-install-boot/stage1.sh) | Stage 1 must check ownership before OS handover without loading application definitions. Preserve the hold path and surface problems through the existing Go to shell interface. |
| [Memory OS](../stage0/rootfs/usr/local/lib/ec2-install-boot/stage0.sh) and [status](../report.go) | Hold skips the disk checks. Held status can repeat previous image names. The installer configures a detected PERSISTENT volume for shared data. |
| [Current scope limits](two-os-disks-design.md#13-what-this-does-not-solve) | Current boot logic assumes one operator. Claiming a shared pool needs a new explicit rule for competing operations. |

## Acceptance cases

### Permutations

1. Cross pool tag and role tag classes. For each use absent, empty, malformed, well formed
   but unresolved, and valid. Add a duplicate role ID. Repeat for proven launch, existing
   registration, missing membership after enrollment and unreadable evidence. Only a verified
   launch may create membership. On reboot, ignore placement tags even if they conflict.
   A changed bucket or instance identity must fail closed.
2. For assigned and unassigned marker counts, cross zero, one and two or more. Repeat with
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
   unauthorized destination and attempt to skip release. Reassign to the same role after
   release with a different ownership generation. Refuse the previous generation's rollback.

### Interruptions and manual changes

Inject a crash, timeout and lost acknowledgement at each boundary. Restart the operator and
boot the machine again. Repeated reads and reboots must make **zero membership writes**.

| Interruption | Expected safe result |
|---|---|
| Before enrollment or after only the registration record | Stay in memory. No guest enrolls itself. Only explicit recovery can complete a pending enrollment. |
| After a claim, before hold or before rechecking the source | The instance is unavailable to a second operator. No install starts on the new owner's behalf. |
| After removal of the old marker, before creation of the new one | Missing membership is visible as a blocked transition. No tag fallback. |
| After the new marker, before final verification | Pending operation prevents allocation and OS boot. A plausible marker is insufficient. |
| During settings lookup, stage 1 download, just before formatting or before deleting hold | Recheck operation identity, membership and request. Stop if superseded. A newer emergency hold survives. |
| After disk 1 succeeds and disk 2 fails, or before final boot selection | Current assignment remains. No automatic standby, no unauthorized rollback and no repeat wipe of a completed disk on cleanup retry. |
| During release, while any old access or volume remains | Keep the old assignment or a blocked transition. No new pool membership is eligible. |
| After cleanup and final reservation, before the operation commits | Verify the existing intent and cleanup before making the reservation eligible. No automatic retry into a different pool. |

Test through the CLI, API, UI, bucket check and both Go builds. Check mutation counts, exact
S3 keys, conditional conflicts, no unexpected reboot and no changes to protected disk contents.
Use fake AWS and QEMU for the boot paths. Validate fixed IP retention, identity isolation
and storage replacement on real EC2 only with separate authorization.
