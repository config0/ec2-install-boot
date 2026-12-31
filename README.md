# ec2-install-boot

Install a new OS on the spare disk of an EC2 instance, boot it, and keep the old disk for rollback.
The Go CLI writes boot requests to S3 and asks EC2 to reboot. Each boot reads the request before starting
an installed OS.

> [!WARNING]
> The Go utility enforces the S3 convention. Only the documented combinations of markers
> are valid. The utility flags inconsistent requests and refuses to run them. `--yes`
> confirms a valid action and never overrides a validation error.
>
> [Writing directly to S3](#use-your-own-tool) bypasses the utility's checks at write time.
> You can leave the bucket in an inconsistent state or trigger an unexpected boot or disk wipe.
> Run `ec2-install-boot check` before removing `hold` or rebooting.

## Nuke and redo

**Machines are replaceable. Do not debug or repeatedly repair one in production.** S3 holds the current
intent, the reports and the identity of each installation. The Go utility enforces consistency.
There is no database or detailed history to maintain.

**Prove the image pair before production.** The operator does this work. This project's CI does not do it for
your images, and an SSM connection alone proves nothing about your service.

1. Build and test a matching stage 1 and stage 2 OCI image pair together in your CI.
   Give both images commit tags that never move.
2. Choose hardware that matches the image architecture and has the devices and drivers you tested.
3. Prove install, boot and the service in dev, then in staging, on hardware that represents production.
4. Promote the same pair, settings and scripts to production. Keep the tested definition available.
   Give each changed script a new name. The installer reads scripts at install time, so replacing a script
   in place would change what the old definition installs.

**In production, ask one question. Does it work?** If not, a person chooses one of two recoveries.

| Choice | What you do | When |
|---|---|---|
| **Level 2** | Pick one disposable OS disk. Wipe it and install a known working, tested image pair through the memory OS. Replace the OS volume first if it is faulty. | The memory OS works and the hardware is good. |
| **Level 0** | Replace the whole EC2 instance from a known good, compatible AMI. | Level 2 failed. Go straight here for bad hardware, an architecture mismatch or an unavailable disk 0. |

The levels are policy names. They are not boot stages, disk numbers, commands or automation.
Never wipe shared data to recover an OS. Reinstalling or rolling back an OS does not roll back data.

For example, someone pairs an x86_64 (x64) OCI image with an ARM64 EC2 instance. The image cannot run there.
Do not debug the production machine. Start over with a tested x86_64 Nitro instance and the matching AMI.
This project does not support ARM guests.

If a problem repeats, investigate it upstream in the image, the CI or the hardware selection.
[Recover a broken machine](#recover-a-broken-machine) has the commands.

## Laptop quick start

With Docker running, [install and test the CLI](#install-from-docker-hub) or give your agent
[the laptop setup prompt](AGENT_PROMPT.md). Both use the published Docker Hub image.
You need no checkout, build tools or AWS account for the local checks.

## Deploy and roll back

For example, keep Rocky Linux on disk 1 and deploy Ubuntu to disk 2. Each disk uses its own
definition. In the UI, open the machine, press **Install**, choose disk **2** and the Ubuntu
definition, and confirm. To return to Rocky, press **Boot** and choose disk **1**. Rollback is manual.
The memory OS lives on disk 0. The optional shared data volume uses the label `PERSISTENT` and
mounts at `/data`. It has no boot number.

Before a new OCI image pair reaches production, use the Go utility to install and boot it on a
[disposable test instance](docs/aws-test-plan.md) in dev, then in staging. Verify the application and recovery
through the memory OS. Then [promote the same pair](#nuke-and-redo).

Use a new x86 Nitro instance from this project's AMI with at least 2 GB of RAM and
[the required permissions](#iam-permissions). The AMI provides disk 0 and disk 1 (`/dev/sdb`).
Attach a second clean OS volume at `/dev/sdc` or `/dev/xvdc`. Both installations mount a separate
filesystem labelled `PERSISTENT` at `/data`. Rollback leaves changes to shared data in place.

The example uses two existing [definitions](#the-bucket), `web-v41` and `web-v42`, each with a matching
stage 1 and stage 2 image. Create the team, the application and the role before launch, one at a time.
The Go utility never creates a missing parent.

```sh
export EC2_INSTALL_BOOT_BUCKET=my-bucket AWS_REGION=eu-west-1
ec2-install-boot team create ops
ec2-install-boot application create ops/web
ec2-install-boot role create ops/web/server --definition web-v41
```

Enable instance tags in metadata. Launch with `ec2-install-boot-bucket=my-bucket` and
`ec2-install-boot-pool=unassigned/ops/web`. Verify the account, region, bucket and new EC2 ID.
Enrollment with `--yes` confirms a new, clean, trusted launch. It reboots the machine once through EC2 when
the memory OS reported before the enrollment. Wait for the memory OS to report
under the [standby hold](#standby-and-instance-reuse) and check `READY` before assigning the instance.

```sh
ec2-install-boot standby enroll i-0abc123 --yes
ec2-install-boot standby list
ec2-install-boot standby assign ops/web/server --id i-0abc123 --yes
ec2-install-boot instance show i-0abc123
```

**The first install wipes one disk and boots it.** Check the role, target and images first.
While `PREPARING` is true, install one disk and boot the same disk. The Go utility refuses `workflow setup`
and the boot of a disk without a completed install. It removes `prepare` with its next request after the install.

```sh
ec2-install-boot workflow deploy i-0abc123 --disk 1
ec2-install-boot instance verify i-0abc123
aws ssm start-session --target i-0abc123
```

`instance verify` asks the running OS over SSM which installation it is, and compares the answer with S3.
The health of the application needs its own check. In the session, send a request to the application
and check the expected response from `web-v41`. Stop if any check fails. Exit the session and deploy
from the operator shell. Repeat the checks for disk 2 and `web-v42`.

```sh
ec2-install-boot workflow deploy i-0abc123 --disk 2 --definition web-v42
ec2-install-boot instance verify i-0abc123
```

To roll back without reinstalling, boot disk 1. This cancels any pending installation.

```sh
ec2-install-boot workflow boot i-0abc123 --disk 1
```

Without `--disk`, deploy selects the inactive OS disk when the utility can tell which disk runs. With two
OS volumes attached it refuses an implicit target when status is missing, when status is `runs` during an
install, or when `boot/` already names an OS and the utility cannot be sure which disk runs. Name
`--disk 1` or `--disk 2` explicitly. `--yes` is still required when the install may wipe the disk that runs
now, including when the running OS is uncertain. On a single OS volume, deploy targets disk 1 and can wipe the running OS.

After preparation, `workflow setup` wipes every attached OS disk and boots disk 1. A workflow's
`--definition` replaces each target disk's settings with the named definition. Setup, deploy and boot workflows
each write the request and reboot the instance once through EC2.
`--no-wait` skips waiting for status and SSM after requesting the reboot. Follow progress with
`ec2-install-boot workflow watch i-0abc123`. `ec2-install-boot workflow repair i-0abc123` sets `hold` and
reboots into the memory OS with SSM, leaving both OS volumes untouched. It repairs nothing by itself.
When a machine does not work, [reinstall or replace it](#recover-a-broken-machine).

## The three stages

| Stage | Where it runs | What it does |
|---|---|---|
| Memory OS (stage 0) | RAM, loaded from disk 0 | Runs SSM, installs the requested disks, and writes their stage 1 files to disk 0. |
| Stage 1 | RAM, loaded from `/disk1/` or `/disk2/` on disk 0 | Reads S3 and starts its OS by switch root or kexec, or selects another boot target and reboots. |
| Stage 2 | An ext4 volume labelled `DISK1` or `DISK2` | Runs the installed OS and the application. |

GRUB reads the markers on disk 0 (`BOOT_CTRL`). A fresh disk has neither marker, so GRUB starts the
memory OS. With `/grub-disk1` or `/grub-disk2`, GRUB loads the corresponding stage 1 and its kernel options.
Only the memory OS and stage 1 read S3 during boot. The [GRUB layout](docs/two-os-disks-design.md)
explains how they change the selection without rewriting `grub.cfg`.

## The bucket

List the S3 keys or run `find instances -type f` on a synchronized copy to see assignments and pending requests.
Read each instance's `status` for the latest boot report. The CLI, UI and optional local HTTP API share the Go
utility's consistency checks. [Other writers](#use-your-own-tool) must follow the same file conventions themselves.

The bucket tag tells both boot stages where to read. Only the operator uses placement tags
for [enrollment](#standby-and-instance-reuse). Each registered ID has exactly one empty
membership object. The tree shows possible keys. Only some appear together.

```
my-bucket/
├─ membership.lock                        temporary lock for membership writers
├─ used/<instance id>                     permanent empty claim
├─ teams/ops/
│  ├─ .created_at                         creation time in epoch seconds. Written once
│  └─ web/
│     ├─ .created_at                      the same for the application
│     └─ server/
│        ├─ role-7b382c.id                empty marker for the unique application role ID
│        └─ definition.env                DEFINITION=web-v41 and optional settings
├─ definitions/<name>/definition.env      shared settings
├─ scripts/<name>                         names in STAGE0_SCRIPTS and STAGE2_SCRIPTS
└─ instances/<instance id>/
   ├─ assigned/ops/web/server              replaces the pool marker on assignment
   ├─ prepare                              temporary empty marker until the first install is done
   ├─ hold                                 fresh token. Wins over every other request
   ├─ status                               the memory OS and stage 1 report here
   ├─ boot/                                at most one boot marker
   │  ├─ disk0                             the memory OS, same as no boot file
   │  ├─ disk1                             boot OS 1
   │  └─ disk2                             boot OS 2
   ├─ disk1/
   │  ├─ definition.env                   settings for disk 1 only
   │  ├─ install                           wipe disk 1 and install the images named in its JSON body
   │  ├─ nextboot                          empty. After install, boot disk 1
   │  └─ installed.json                    the last completed install. Written by the memory OS
   └─ disk2/                               the same layout for disk 2
```

Write a fresh unique ID in the body of `boot/disk0` every time, even for a repeat or cancellation.
The Go utility generates random text. Other tools can use a new UUID for each request.
Write `hold` for repair or `standby` for a pool in the `hold` body, then one space and fresh random
text. Never reuse a token. Leave `boot/disk1`, `boot/disk2` and `nextboot` empty.

**Each install has an identity.** The Go utility writes it as the body of `diskN/install`. An empty body is invalid.

```json
{"installation_id":"3f0c7a52-6d0e-4a43-9d6e-0b8a4f1f2c11",
 "stage1_image":"docker.io/org/app:v1-stage1","stage1_digest":"sha256:<64 hex digits>",
 "stage2_image":"docker.io/org/app:v1-stage2","stage2_digest":"sha256:<64 hex digits>"}
```

`installation_id` is a new UUID for every install, also when the same image is installed again. The Go utility
looks up both digests in the registry when it writes the request, and refuses the request when it cannot.
The memory OS installs these digests, so a tag that moves or a definition that names another image later has no
effect on a waiting install. The definition may even stop naming images. Scripts and the other settings still come from
the definition at install time, and a mistake in them stops the install.
When the install is complete, the same JSON is in `/etc/ec2-install-boot.json` of the new OS and in
`diskN/installed.json`. `instance verify` compares these two.

Membership and preparation are separate checks. The same 13 request states apply after preparation.
During preparation only one install with an optional `nextboot` of the same disk is valid, or a boot of a disk
that has `installed.json`.

| Request | What happens at the next boot |
|---|---|
| `hold` | Stay in the memory OS with SSM. Touch no OS disk. Wins over every other file. |
| `boot/disk1` or `boot/disk2` | Stage 1 of that disk starts its OS when it is installed. |
| no `boot/` file | Same as `boot/disk0`. Stay in the memory OS unless an install is pending. |
| `diskN/install` with `boot/disk0` | The memory OS wipes disk N and installs. Without any `nextboot` it stays in the memory OS afterward. |
| `diskN/install` and `diskN/nextboot` | Install disk N, then reboot into that OS. A single `nextboot` may also select the other disk if it already has an OS. |
| `disk1/install` and `disk2/install` | Install both OS disks in one pass, then obey `nextboot` if it is set. |

You cannot combine `install` with `boot/disk1` or `boot/disk2`. The Go utility enforces the 13 valid states and the
error cases. The full table is in [two-os-disks-design.md](docs/two-os-disks-design.md).

`definition.env` is text. Nothing runs it. Each OS disk can override settings independently. This example assumes the referenced images and scripts exist.

```
STAGE1_IMAGE=docker.io/config0/ec2-boot-image-rocky:10-stage1
STAGE2_IMAGE=docker.io/config0/ec2-boot-image-rocky:10-stage2
TRANSITION=switchroot
KERNEL_OPTIONS=loglevel=4
STAGE0_SCRIPTS=10-prepare-data-disk.sh,50-install.sh
STAGE2_SCRIPTS=10-hostname.sh,20-join-cluster.sh
```

Each key is looked up on its own. The first file that has the key wins. Lists are not merged.

1. Direct keys in `instances/<instance id>/disk<N>/definition.env`.
2. The shared definition named by the disk's optional `DEFINITION`.
3. Direct keys in `teams/<team>/<application>/<role>/definition.env`.
4. The shared definition named by the role's required `DEFINITION`.
5. Common settings in `definitions/default/definition.env`, if present.

Both references must name an existing `definitions/<name>/definition.env`. A disk can select
another shared name, never a role path. Unassigned or invalid membership inherits nothing,
including defaults. There is no group tag lookup.

Run `ec2-install-boot check` to find invalid settings. A malformed file blocks the affected install.
The memory OS checks every requested image and script before wiping either disk. Stage 1 can still
start an installed OS with a broken definition if ownership checks pass.

`KERNEL_OPTIONS` accepts one line without double quotes, dollar signs or backslashes. The memory OS
writes it to `/diskN/options.cfg` at install time and when selecting that OS. After changing options
with `instance set ID --disk N --kernel-options "loglevel=4"`, boot through the memory OS to refresh
the file. Both GRUB and kexec use the stored options.

### Scripts

Each OS disk has its own `STAGE0_SCRIPTS` and `STAGE2_SCRIPTS` from the lookup in "The bucket". `STAGE0_SCRIPTS` run during
the install of that disk only, in place of the built-in install for that disk. `STAGE2_SCRIPTS` are copied onto that OS
volume during the same install, and the stage 2 image runs them at every boot. Stage 1 gets nothing.

- A name has letters, digits, dots, dashes and underscores, and begins with a letter or a digit. A space, an empty
  item or another character is an error in the CLI and in `check`. The memory OS refuses the install in preflight and stays,
  before any disk is wiped.
- The key only selects. On a given disk the scripts run sorted by name, in byte order as `run-parts` does, not in the order
  of the key. Use fixed-width prefixes such as `09-` and `10-`. With unpadded numbers, `10-` sorts before `9-`.
- Every machine's role can read every script. Never put a password or a token in one.

#### STAGE0_SCRIPTS

The memory OS checks `hold` first. If set, it stays in memory and skips installation.
Before wiping either disk, it validates every requested install, identifies distinct target devices,
checks image availability and downloads all named scripts. A `nextboot` target must already be
bootable or be part of this install.

The memory OS installs disk 1 first if requested, then disk 2. It removes the target's `/diskN/image`
and `/diskN/owner` files on disk 0 before running the built-in installer or custom scripts. Scripts run as
root with `EIB_DISK=1` or `EIB_DISK=2`. Call the built-in installer from a script to install just that disk.
The parent process handles S3 cleanup, GRUB selection and reboot. Before each built-in wipe and before it
clears request markers after a disk finishes, the memory OS reads S3 again. Hold or a superseding request
stops cleanly. Formatting that has already started is not reversed.

The following example uses `STAGE0_SCRIPTS=10-prepare-data-disk.sh,50-install.sh,90-report.sh`.
Use the first script only if `/dev/sdf` is reserved for a blank data volume you want to format.

```
#!/bin/sh
# 10-prepare-data-disk.sh: a filesystem for /data on the EBS volume attached as /dev/sdf, only when that volume is blank
set -eu
for disk in /dev/nvme*n1; do
  nvme id-ctrl --raw-binary "$disk" > /run/id
  [ "$(dd if=/run/id bs=1 skip=3072 count=32 status=none | tr -d ' \0' | sed 's|^/dev/||')" = sdf ] || continue
  found=$(wipefs -n "$disk")  # on a line of its own: if wipefs fails, the script stops here
  [ -n "$found" ] || mkfs.ext4 -q -L PERSISTENT -O ^orphan_file,^metadata_csum_seed "$disk"
done
```

```
#!/bin/sh
# 50-install.sh: EIB_DISK is already set to 1 or 2 for this disk
exec /usr/local/lib/ec2-install-boot/boot.sh --built-in
```

```
#!/bin/sh
# 90-report.sh: list the devices in the boot journal
lsblk -o NAME,SIZE,LABEL
```

- The built-in installer writes the stage 1 files, formats and fills the target OS volume, then writes
  `/diskN/image` last. If the scripts leave no complete installation, the memory OS stays and keeps
  `diskN/install` in S3.
- A script that does not call the built-in installer must copy `/run/ec2-install-boot/diskN/installation.json`
  to `/etc/ec2-install-boot.json` in the new OS. Without that file `instance verify` says `unverified`.
- Before a disk changes, the memory OS deletes its `installed.json`. An interrupted install therefore leaves
  no claim about what is on the disk. The request stays in S3 and the next boot starts it again.
- A failing script stops the pass. The memory OS leaves later disks alone. If metadata, S3 or the registry
  is unreachable (exit 75), the memory OS retries every ten seconds. Make scripts safe to run again.
  Stage 1 hands over to the memory OS after five minutes of connectivity failures.
- The memory OS writes `installed.json` and then clears each completed disk's install request. On the last disk, it removes `nextboot`
  first, then the last `install`, then selects the requested OS in S3 and GRUB and reboots.
  Without `nextboot` it stays in memory.
- The status file includes recent boot journal output. Never print secrets.

#### STAGE2_SCRIPTS

The memory OS replaces the contents of `/etc/ec2-install-boot/stage2.d/` on the selected OS volume
with the downloaded scripts, mode 0755. The stage 2 image supplies the service that runs them.

> At every boot, after the network is online, the image runs every executable file in that directory as root, in
> sorted order, stops at the first failure, output in the journal. An empty or missing directory is not an error.

- [ec2-boot-image-ubuntu](https://github.com/config0/ec2-boot-image-ubuntu) and
  [ec2-boot-image-rocky](https://github.com/config0/ec2-boot-image-rocky) do it with `stage2-scripts.service`. An image
  built `FROM` them has it too. An image from elsewhere must carry the same, or `STAGE2_SCRIPTS` does nothing on it.
- That unit also waits for the mount of `/data` (`After=data.mount`), and another image should do the same. The mount is
  `nofail`, so the boot does not wait for it. A script that comes first writes to the OS volume, and the next install wipes
  that volume. When the disk of `/data` is missing, the scripts and `multi-user.target` come 90 seconds later. SSM does not wait.
- A script or a list that you change reaches a machine at its next install of that disk, not at its next boot.

## Standby and instance reuse

A role is a lowercase `team/application/role` path. `role list` shows the unique, immutable ID
without the `.id` suffix. `role set` changes the shared definition. Keep referenced roles in place.
An application role grants no IAM permissions.

Teams, applications and roles are created and deleted one at a time. Each needs its parent first. A team or an
application without children stays until you delete it. The Go utility deletes only empty ones and never deletes
children. When roles use a path that has no `.created_at`, `team list` or `application list` shows `EXISTS` as no.
Create the team or the application once before you add to it. Machines of these roles boot either way.

`role create` writes the definition first and the role ID last, and reads the role back before it reports success.
If it stops in between, the role has no ID and nobody can use it. Other roles and machines are not affected.
Run the same `role create` again to finish it, or `role delete` to remove it. A second `role create` with another
definition is refused.

Supply exactly one EC2 placement tag at launch. Use `ec2-install-boot-pool` for a reservation or
`ec2-install-boot-role-id` with the ID from `role list` for direct assignment under hold.
Missing, empty, ambiguous or conflicting placement fails enrollment. The memory OS waits for an
operator. Neither boot stage enrolls a machine or changes membership. Later tag edits have no effect
on ownership. A disk, a status report or an empty S3 listing never establishes a new launch.

`standby list` shows all known IDs, including unregistered and invalid machines. Compare the
membership under `instances/<id>/` with the exact empty object `used/<id>`.

| Membership | No use marker | Use marker present |
|---|---|---|
| One valid `unassigned` pool | Check readiness | Blocked |
| One valid `assigned/team/application/role` | Blocked | Assigned, never available again |
| Missing, malformed or conflicting markers | Blocked | Blocked |

Read every page of raw keys, including trailing slashes. A failed read cannot prove absence.
Inspect errors even under hold. Keep a blocked machine in memory for inspection. Emergency
hold remains available. Neither `--yes` nor a reboot repairs ownership.

Enrollment writes a standby hold. Before reservation or assignment, the memory OS must
report `stays` on `disk0` with both OS images blank. In the same S3 listing, the `LastModified`
time of `status` must be strictly later than the time of the current `hold`.

For a pool or a direct role, the enrollment preview warns that EC2 may reboot the selected machine once.
If a report already exists, the Go utility checks permission to reboot before enrolling the machine.
After verifying enrollment, the utility requests a reboot only when the report is older than the hold or has
the same timestamp. Repeating a completed enrollment, `standby reserve` and `standby assign` never reboot.

If there is no report, the utility lets the first boot finish. If the memory OS could not write its first
report because S3 access was denied, restore access first. If the report is still missing or EC2 did not
confirm the requested reboot, leave the standby hold unchanged and run `aws ec2 reboot-instances --instance-ids ID`.
Use the same recovery if the first report arrived after verification with the same timestamp as the hold
and the machine is still waiting for a newer report.

For a pool, check `standby list` for `READY`. After a direct role enrollment, wait until the machine page allows **Install**.
For pool readiness, the instance must be running and the underlying request
must be state 2, with no OS selected, pending work or disk overrides. An emergency hold blocks allocation.
Held status and SSM cannot prove clean disks or retired access. Verify both independently.

For `ops/web/server`, automatic assignment tries ready machines in `unassigned/ops/web/server`,
then `unassigned/ops/web`, `unassigned/ops`, then `unassigned`, ordered by instance ID within
each pool. Match whole components only. Every named scope needs a defined role beneath it or
at the exact path. Use `standby reserve ID POOL --yes` to move a ready reservation explicitly
with authority over both scopes. A reservation grants no install rights.

For either assignment path the Go utility creates `used/<id>` with `If-None-Match: *` before
writing the assignment. Only the winner proceeds under hold. The writes are separate. On a
conflict, interruption or uncertain result, inspect S3 under hold. Never clear a claim to retry.
A failed first install keeps the assignment and `prepare`. There is no release or reset command.

**To change roles, replace the EC2 instance.** Reuse the Terraform configuration and check
that the [plan shows a replacement](https://developer.hashicorp.com/terraform/cli/commands/plan).
EC2 gives the replacement a new instance ID. Leave the old ID in `used/`.
To keep a fixed IP, explicitly plan the transfer of an Elastic IP or a reusable private
address. EC2 releases an [automatically assigned public IPv4 address](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/using-instance-addressing.html) on termination.

**Manual exceptions erase evidence.** Before any [manual reuse](docs/standby-membership-design.md#manual-reuse),
isolate the machine under hold, stop all writers and installers, revoke old access, detach old data
including `PERSISTENT`, and verify trusted disk 0 and clean OS volumes. Retire old requests and
overrides. Replace the instance if cleanup is uncertain. S3 records no history in the claim.
Deleting the claim manually destroys the only evidence of use and does no cleanup. A consistent
edit to both markers or a direct role swap can hide prior ownership.
Checks run on reads and cannot stop a running OS or undo a wipe.

**Upgrades require new boot images.** Launch from an AMI with membership checks in the memory OS
and install matching images with the checks in stage 1. The memory OS records the EC2 ID and role ID
in `/diskN/owner` on disk 0 for each install. Both boot stages require a match, including for rollback.
Existing installations without proof of ownership cannot be adopted by changing tags or settings.

**Upgrade a fleet in this order.** The boot stages must read the new files before the Go utility writes them.

1. Add the [instance rights](#iam-permissions) for `diskN/installed.json`. Without the delete right the memory OS
   stops before it wipes a disk.
2. Publish the AMI and the stage 1 images. A memory OS or a stage 1 without this reader fails on `.created_at`,
   on a filled `install` and on the first install with `nextboot`. Replace the machines that run it, or finish their
   pending installs first. The memory OS on disk 0 changes only with a new instance.
3. Use the new Go utility for requests, and only then create teams and applications.

A disk that was installed without an identity still boots. Its `instance verify` says `unverified` until the next
install of that disk.

## Use your own tool

To inspect a request and the latest status with the AWS CLI, set `B` to the bucket name and `ID`
to the instance ID. The status object appears after memory OS or stage 1 first reports.

```sh
aws s3api list-objects-v2 --bucket "$B" --prefix "instances/$ID/"
aws s3api get-object --bucket "$B" --key "instances/$ID/status" status.txt
```

Never write `diskN/installed.json`. It says what the memory OS has installed.

For a verified assignment after preparation, the table shows all boot request objects after
removing `hold`. Preserve membership, settings and status.

| Action | Markers |
|---|---|
| Cancel pending installs and stay in memory | `boot/disk0` |
| Boot the installed OS on disk 2 | `boot/disk2` |
| Install disk 2 and stay in memory | `boot/disk0`, `disk2/install` |
| Install disk 2 and boot it | `boot/disk0`, `disk2/install`, `disk2/nextboot` |
| Install both and boot disk 1 | `boot/disk0`, `disk1/install`, `disk2/install`, `disk1/nextboot` |

Role and standby writers share one `membership.lock` for the whole bucket. Create it with
`If-None-Match: *` and a fresh random token. Read back the token and release only with
`If-Match` on its ETag. There is no automatic recovery. If a lock remains, stop competing
writers and verify the owner has stopped. Inspect the affected keys before conditional removal.

Coordinate request writers separately. Confirm the wipe and write a fresh repair token to `hold` first.
Save the ETag from the write. The memory OS checks again before formatting and uses `If-Match`
to delete `boot/disk0`. A fresh ID for every request protects against delayed deletes.
Cancellation cannot undo formatting already in progress.

1. Set one boot marker. For `boot/disk0`, write a new ID. Replace or remove `nextboot` on both disks, then
   do the same for `install`. Write [the JSON identity](#the-bucket) with a new UUID and both digests as the body
   of each `install`. Use an empty object for `nextboot`. A `nextboot` without an install is invalid.
2. List the prefix again. Check the requested disks, images and any errors under hold with
   `ec2-install-boot instance show "$ID"` using the same bucket and region.
3. Delete only your own `hold` last with `If-Match` on the saved ETag. A newer hold must survive.
   Read back the complete request and reboot through EC2 only if it matches.
   On a failed write or unexpected result, stop and inspect the prefix before rebooting.

A direct upload replaces a whole `definition.env` file. Use the ETag from the last read with
`--if-match` to avoid overwriting a concurrent edit. The CLI's `instance set` merges individual keys.
Restrict write access to requests, definitions and scripts as described in [IAM permissions](#iam-permissions).

## What each stage does

GRUB selects a starting point on disk 0. The boot scripts then read the request in S3.
[Stage 1](stage1/rootfs/usr/local/lib/ec2-install-boot/stage1.sh) writes status but leaves the
request files alone. On failure stage 1 tries to publish `runs` with `BOOT=disk0` before rebooting into the
memory OS. The [memory OS](stage0/rootfs/usr/local/lib/ec2-install-boot/stage0.sh)
handles installs and updates the request as each disk finishes. With `hold` it touches no disk. With
`boot/disk0` and one or two `install` markers it checks definitions, images and volumes, compares
`REQUEST_AT` from `self show` again before any wipe, installs disk 1 then disk 2 when both are requested,
and updates S3 after each disk completes. `REQUEST_AT` is an opaque line for `boot/disk0`, built from its
S3 LastModified and ETag, and compared as a whole line after definition reads and before wipe.

| Request | If GRUB started stage 1 | If GRUB started the memory OS |
|---|---|---|
| Hold | Clear the GRUB selection and reboot | Stay with SSM without mounting the disks |
| Invalid request | Return to the memory OS | Explain the error and stay |
| Disk 0 or no selection | Return to the memory OS | Run any requested installs, otherwise stay |
| Installed OS | Start it if it is this stage 1's disk. Otherwise select the other stage 1 and reboot | Refresh the selected OS's kernel options, select its stage 1 and reboot |

A disk needs a matching `owner` and nonempty `image`, `stage1-vmlinuz` and `stage1-initrd.img` files in its directory on
disk 0. Stage 1 mounts the selected OS by label and checks its init files and installed image name
against disk 0. If the OS is missing or damaged, or systemd refuses the transition, stage 1 tries
to leave a reason in `/note` on disk 0 and reboot into the memory OS. After checking for hold,
the memory OS consumes a note once, reports it and stays for inspection.

The [boot loop](rootfs/usr/local/lib/ec2-install-boot/boot.sh) retries connectivity failures every
ten seconds. After five minutes stage 1 returns to the memory OS without a failure note. The memory OS
keeps trying. If GRUB cannot load either boot environment, S3 changes alone cannot recover the instance.

### The status

`instances/<instance id>/status` is what the machine writes for operators and the CLI. Stage 2 writes nothing.
Stage 1 continues booting even if its status write fails.

The first line is `<time> <build version or unknown> <word>`. Next come `BOOT=`, `DISK1=` and `DISK2=`
with the image name on each OS disk, or empty when none. Then come the last lines of `ec2-install-boot.service`.

| Word | Meaning | BOOT |
|---|---|---|
| `runs` | The memory OS is working, often during an install | `disk0` |
| `stays` | The memory OS waits. The log says why | `disk0` |
| `starts` | Stage 1 is starting its OS | `disk1` or `disk2` |

On `runs`, the timestamp on the first line is the start of the current install work. The memory OS keeps it
across retries while the log lines below may change. In a dual install it advances once when disk 1 is done
and disk 2 is about to start, and status for that phase is published before the disk 1 `install` marker is
removed. If the upload for disk 2 fails twice, the memory OS stops and leaves the request markers.
That header time is not the S3 LastModified of the status object, which moves on every upload.

When status is `runs` but `boot/` already names an installed OS, the CLI cannot tell which disk runs.
Stage 1 reports `starts` before handing control to stage 2. Both the memory OS and stage 2 run an SSM
agent. If stage 1 and the memory OS both fail to report recovery, even a recent ping can be from the
memory OS.

With `hold` the memory OS does not mount the OS disks. `DISK1` and `DISK2` are copied from the previous status.

`ec2-install-boot instance show` and `instance list` add `SYNC`, `CURRENT_BOOT` and `REQUESTED_BOOT`.
`CURRENT_BOOT` comes from `BOOT=` in the newest status. It is `unknown` when status is missing.
`REQUESTED_BOOT` comes from the request files. `SYNC` is `needs a reboot` when the request and status disagree,
or when `hold`, a `boot/` file or a `diskN/install` is newer than the status. Otherwise it is `in sync`.
Without valid status, `SYNC` is blank.
When `STATUS` is `starts` and `CURRENT_BOOT` is `disk1` or `disk2`, that OS is the one that was starting.
The utility uses that to see which disk a deploy would wipe.

`instance show` adds what the machine page of the UI uses. `ACTIVE` is the disk of the OS that runs, `disk0` for the
memory OS. It needs a report newer than every request and an SSM ping after that report from the last 10 minutes.
Otherwise it is `unknown` and `ACTIVE_UNKNOWN` says why. `PROGRESS` is `pending`, `failed` or `timeout` for a request
that is not complete, and empty otherwise. `PROGRESS_GOAL` is the disk that it boots. It is `unknown` while the memory OS
replaces the boot files after an install, and after a failure there, because S3 then no longer says it. `DISKn_INSTALLED_*` comes from `installed.json` and
`DISKn_REQUESTED_*` from a waiting `install`.

`instance verify ID` runs `cat /etc/ec2-install-boot.json` in the running OS through SSM Run Command. It asks only
after the last request has reached an installed OS. Listing and showing machines never runs a command.

| Result | Meaning |
|---|---|
| `verified` | The running OS has the UUID, images and digests of the last completed install on its disk. |
| `mismatch` | The running OS has another identity. |
| `unverified` | SSM did not answer, a record is missing, or the last request is not complete. |

None of the results says whether the services of the OS are healthy. The Go utility stores no result.

`instance list` and `instance show` report `SSM` and `SSM_LAST_PING` in the CLI and API. For AWS
`Online`, the Go utility shows `Stale` if the last ping is more than 10 minutes old and `Unknown`
if AWS omitted the time. Otherwise it shows `Online`. It keeps `ConnectionLost` and shows
`not registered` when SSM has no entry. If the read fails, both fields are `not read` (`null` in JSON).
`SSM_LAST_PING` keeps the reported time when available and is `null` in JSON when missing.

### Switch root and kexec

Stage 1 is built as an initramfs. GRUB passes `rd.systemd.unit=multi-user.target` and `eib.disk=1` or `2`.
`/etc/initrd-release` is in the image so PID 1 treats stage 1 as an initramfs.

For `TRANSITION=switchroot`, stage 1 mounts the OS volume read-only on `/mnt/target`, copies kernel modules
from stage 1 when stage 2 has none for this kernel, writes status `starts`, and isolates
`ec2-install-boot-switch-root.target`. Then `switch-root.sh` stops udev, kills stray processes, brings
network links down and clears network state under `/run` before `systemctl switch-root`. Stage 2 keeps the
kernel and command line from disk 0, with `selinux=0` because OCI layers carry no SELinux labels, and brings
up its own network and time sync.

For `TRANSITION=kexec`, stage 1 loads the newest `/boot/vmlinuz-*` on the OS volume that has a matching initrd,
adds `root=LABEL=DISK1` or `DISK2`, `console=ttyS0`, `selinux=0`, `systemd.tty.term.console=dumb` and the
`KERNEL_OPTIONS` stored in `/diskN/options.cfg` on disk 0, then runs `systemctl kexec`.

Published stage 1 image tags from older builds may not include the initramfs layout above. Use a stage 1 and
stage 2 pair from the same build, as in the table below.

### OS disks and labels

Disk 0 is labelled `BOOT_CTRL`. It holds GRUB, the memory OS, `/disk1/` and `/disk2/` for each stage 1, and
`/grub-disk1` or `/grub-disk2` to choose which stage 1 GRUB loads.

OS 1 is the whole volume labelled `DISK1`, normally the AMI disk at `/dev/sdb` or `/dev/xvdb`. OS 2 is labelled
`DISK2`, usually a volume you attach at `/dev/sdc` or `/dev/xvdc`. The name inside Linux such as `/dev/nvme1n1`
can change between boots.

The memory OS picks the target volume in [disks.sh](stage0/rootfs/usr/local/lib/ec2-install-boot/disks.sh).
It excludes the boot disk and NVMe instance storage. A unique matching filesystem label takes priority.
Without a match, only a disk without signatures is eligible. The memory OS reads the EBS name from
the NVMe controller and looks for `sdb` or `xvdb` for disk 1, and `sdc` or `xvdc` for disk 2.
Duplicate target labels and ambiguous matches stop the install. When EBS names are unavailable,
as in QEMU, only disk 1 may use a sole blank disk. Disk 2 needs its label.

A filesystem labelled `PERSISTENT` on any volume is mounted at `/data` in stage 2. The install adds a `nofail`
`fstab` line and never formats or changes that volume. Stage 2 runs `fsck` at boot, so create ext4 with flags
the target understands. On Rocky 9 use
`mkfs.ext4 -L PERSISTENT -O ^orphan_file,^metadata_csum_seed`.

The memory OS streams the image to disk without staging the whole download in RAM or `/tmp`.
It formats the OS volume only when the first stage 2 bytes arrive. If the registry sends no data,
the old volume contents remain, but the completion marker on disk 0 has already been cleared.

The memory OS and stage 1 set the clock from the Amazon Time Sync Service at `169.254.169.123`.

## Stage 1 and stage 2 images

Releases from the boot image repositories use paired tags, `<tag>-stage1` and
`<tag>-stage2`, from the same CI run, so the pair has the same kernel. The short tag without a suffix is
the same image as `<tag>-stage2`. See [Own images](docs/own-images.md) to build your own pair.

| Stage 1 | Stage 2 |
|---|---|
| `docker.io/config0/ec2-boot-image-ubuntu:latest-stage1`, `:<commit>-stage1`, `:26.04-stage1` | `:latest-stage2`, `:<commit>-stage2`, `:26.04-stage2` |
| `docker.io/config0/ec2-boot-image-rocky:10-stage1`, `:<commit>-10-stage1` | `:10-stage2`, `:<commit>-10-stage2` |
| `docker.io/config0/ec2-boot-image-rocky:9-stage1`, `:<commit>-9-stage1` | `:9-stage2`, `:<commit>-9-stage2` |

Use a pair of commit tags in `definition.env`: moving tags such as `latest` and `10` change.

A stage 1 image holds `/stage1-vmlinuz`, `/stage1-initrd.img` and `/stage1.sha256`. The recipe is the target
`stage1` of this repository's Dockerfile, with the boot image as `STAGE1_BASE`. It removes the SSM agent,
sudo, the package manager (Rocky only: Ubuntu keeps apt and dpkg) and the unit that runs scripts, and keeps only the kernel modules stage 1 needs (nvme,
ext4, ena, virtio). A stage 2 without modules of its own for that kernel gets a copy of only these.

`STAGE2_IMAGE` must run the scripts in `/etc/ec2-install-boot/stage2.d/`, as "Scripts" says. It must have `/sbin/init` and
`/usr/lib/systemd/systemd`. With `TRANSITION=kexec` it must also
have `/boot/vmlinuz-<version>` and `initrd.img-<version>` or `initramfs-<version>.img`, and the initrd must
be able to mount root by label from an NVMe disk. See [Switch root and kexec](#switch-root-and-kexec).

Both images must be public, or in a private ECR repository (`<account>.dkr.ecr.<region>.amazonaws.com/...`),
which the instance reads with a token it gets with its role. No other registry gets a login. They must be
for amd64.

## IAM permissions

Give each instance role rights on one bucket in the region of the instance. The memory OS and stage 1 share that role.
Scope instance paths to this machine only. The example uses `i-0abc123`.

| Instance permission | Scope |
|---|---|
| `s3:ListBucket` | The bucket. Allow listing `teams/`, `instances/i-0abc123/` and its `boot/` prefix. |
| `s3:GetObject` | Exactly `used/i-0abc123`, plus `teams/*/role-*.id`, `teams/*/definition.env`, `definitions/*/definition.env`, `scripts/*` and `instances/i-0abc123/*` |
| `s3:PutObject` | `instances/i-0abc123/status`, and under `instances/i-0abc123/` `boot/disk1`, `boot/disk2`, `disk1/installed.json` and `disk2/installed.json` |
| `s3:DeleteObject` | Under `instances/i-0abc123/` only, allow `boot/*`, and `install`, `nextboot` and `installed.json` under `disk1/` and `disk2/`. |

Stage 1 only writes status. The memory OS also clears completed requests, records completed installs and selects the next OS.
An OS that runs on the machine shares this role, so `installed.json` is a record and no protection against that OS.
Never grant guests write access to membership, `used/`, `teams/`, `membership.lock`, `prepare`,
`hold`, scripts or definitions. Protect the bucket tag and bind access to the intended bucket and ID.

**Private ECR images**

- `ecr:GetAuthorizationToken` on `*`
- `ecr:BatchGetImage` and `ecr:GetDownloadUrlForLayer` on the repository

**SSM on the machine**

- `AmazonSSMManagedInstanceCore` for the SSM agent in the memory OS and stage 2.
  Operators need their own permissions to start a Session Manager session.

Turn on instance metadata tags and give the instance at least 2 GB of RAM.

Treat access to change scripts and definitions as root access on the machines that use them. Every instance can read all of
`scripts/*`, so no script may hold a password or a token.

**Operator who runs the CLI**

- `s3:GetObject`, `s3:PutObject`, and `s3:DeleteObject` on `definitions/<name>/definition.env`, `scripts/<name>`, and under
  `instances/<id>/` on `hold`, `status`, `boot/*`, `disk1/definition.env`, `disk1/install`, `disk1/nextboot`,
  `disk2/definition.env`, `disk2/install`, and `disk2/nextboot`, plus `s3:ListBucket` on the bucket.
  `disk1/installed.json` and `disk2/installed.json` need `s3:GetObject` only.
  `instance forget` also needs delete access to any other objects under the retired instance prefix.
- For membership, grant read, write and delete access to `membership.lock`, `.created_at`, role ID files and definitions under
  `teams/`, and on `prepare`, `unassigned`, `unassigned/*` and `assigned/*` under authorized instance prefixes.
  Allow reads across the scopes needed to check references and select candidates.
- Allow `s3:GetObject` on `used/*`. Allow `s3:PutObject` only for conditional creation with
  `If-None-Match: *`. Never allow overwrite or deletion, including during retirement.
- `ec2:DescribeInstances` for tags and state
- `ec2:RebootInstances` for `--reboot`, `instance reboot`, `standby enroll`, and workflow commands that reboot
- `ssm:DescribeInstanceInformation`, optional for `instance list` and `instance show`. Without it `SSM` is
  `not read`. Workflows also use it to see that SSM pinged after a new status. That wait is not an SSM session.
- `ssm:SendCommand` on the document `AWS-RunShellScript` and the authorized instances, and `ssm:GetCommandInvocation`,
  for `instance verify` and the machine page of the UI. The Go utility only reads one file with it. The AWS right itself
  is not that narrow: whoever holds it can run any command as root on these instances. Without it, installs and boots
  still work and stay unverified.
- For `check` and every install from a private ECR image, the same `ecr` rights as the instance role. Without them
  `check` says `not checked`, and an install is refused because its digests are unknown.

Enable bucket versioning to retain prior object versions. Restoring request files cannot undo a disk wipe.

## Recover a broken machine

Follow [nuke and redo](#nuke-and-redo). Do not debug the installed OS on a production machine. Run
`ec2-install-boot instance show i-0abc123` once. If `ERRORS` names a mistake in S3, or S3 or the registry is
down, fix that first. A reinstall does not help there. Otherwise choose Level 2 or Level 0.

**Level 2. Wipe one OS disk and install a tested pair**

1. Choose a disk that holds only a disposable OS. Confirm that nothing you need is on it.
   If the broken OS is running and you have two OS disks, the UI offers only the other disk for installation.
   To keep the other disk intact, choose **Boot** first. Start the working OS or disk 0, then install on the broken disk.
2. Only if the OS volume is faulty, swap it. Run `workflow repair` to reach the memory OS under hold, detach the faulty
   volume and attach a blank one under [the same device name](#os-disks-and-labels).
3. Name the disk and a definition with a pair that already works in production or passed staging. S3 does not record
   which pair last worked, so keep a definition with pinned tags for it and keep both images in the registry.

This example assumes that disk 1 holds the broken OS. Name your own disk.

```sh
ec2-install-boot workflow deploy i-0abc123 --disk 1 --definition web-v41
ec2-install-boot instance verify i-0abc123
```

Deploy goes through the memory OS by itself. It stops and asks for `--yes` when the wipe may hit the running OS.
Read the warning before you add it. Then check the service, because `instance verify` proves only which OS runs.
If the machine still does not work, go to Level 0. Do not keep reinstalling.

**Level 0. Replace the EC2 instance**

1. If you use shared data, confirm that its volume survives termination of the old instance.
2. Launch a new x86_64 Nitro instance from a known good, compatible AMI, in the Availability Zone of the data volume.
   [Enroll and assign it](#deploy-and-roll-back). It has a new instance ID. Leave the old ID in `used/`.
3. Stop the old instance, then move the data volume to the new one if you use one.
4. Install the tested pair, run `instance verify` and check the service with its data.
5. Move the traffic, then terminate the old instance.

The rest of this section is reference for the commands and the reports.

**Read the state**

Every boot reads S3 in stage 1 or the memory OS. `ec2-install-boot instance show i-0abc123` and
`ec2-install-boot workflow i-0abc123` show it. `STATUS` is `runs`, `stays`, or `starts` from `instances/<id>/status`.
`STATUS_LOG` is the tail of the boot service. `STATE` and `ERRORS` say whether the request in S3 is valid.

**Reach the memory OS with SSM and leave OS disks alone**

`ec2-install-boot workflow repair i-0abc123` writes `hold` and reboots once. Neither OS disk is wiped. After watch
succeeds, connect with `aws ssm start-session --target i-0abc123`. The utility prints how to mount `DISK1` or `DISK2` read only and
lists `workflow boot`, `workflow deploy`, or `workflow resume` as next steps.

`ec2-install-boot instance hold i-0abc123 --reboot` does the same hold write when you prefer the `instance` command.

**From the memory OS, pick the next step for a verified assignment once preparation is complete**

- Wipe one disk and install a tested pair with `workflow deploy`, as in Level 2.
- Undo a deployment by booting the other OS that still works. `ec2-install-boot workflow boot i-0abc123 --disk 1` cancels pending installs on both disks.
- Continue what S3 already asks. `ec2-install-boot workflow resume i-0abc123` clears `hold` when it is set. Use
  `--yes` to confirm a pending install. After a partial failure, resume retries the remaining install even without a hold.

**Failed or stuck workflow**

`ec2-install-boot workflow watch i-0abc123` reports `done` when S3 has a matching status upload newer
than the request and SSM recorded a ping after the upload. Watch uses the S3 modification time for
the upload. Stage 1 reports `starts` for the requested OS disk. The memory OS reports `stays` for a
memory OS request. A later watch can still report `done` when the ping is now stale or SSM has lost
contact. Watch does not say which installation runs. Use `instance verify` for that, and check the
service itself [before deploying](#deploy-and-roll-back).
With `--once` the Go utility polls once and returns `0` for done, `1` for failure, `2` for a read error
or `3` for pending.

Watch reports failure when an OS boot ends in the memory OS, or an install is still pending when the
memory OS stops to wait. Repair can leave installs pending under hold. Watch also checks for ten minutes
without progress and a fifteen-minute install deadline per disk. Disk 1 is measured from the request time.
Disk 2 in a dual install is measured from the stable `runs` header time after disk 1 completes when status
shows one.

With `--no-wait`, the workflow writes and verifies the request and asks EC2 to reboot, then exits.
Run `workflow watch` afterward to follow the same request.

**Typical symptoms**

- Stage 2 hangs or never answers SSM after it should be up. Use Level 2 on that disk.
- `STATUS` is `stays` and `STATUS_LOG` says stage 1 could not start the OS. Use Level 2 on that disk.
- EC2 refused the reboot after the request was written. The request is still in S3, and an install in it wipes its disk
  at any later reboot. Reboot again with `workflow resume`, or cancel it with `instance boot ID --disk 0`.
- `STATUS` is `runs` and `STATUS_LOG` names the first registry or S3 error, such as `connection refused`,
  after the memory OS retries once. Further retries do not refresh status. Registry or S3 may stay unreachable.
  The memory OS retries by itself until they answer.
- S3 has a mistake (`STATE` is `0` or `ERRORS` is non empty). Inspect ownership before correcting requests. `ec2-install-boot check`
  scans the bucket and names broken requests on live instances.
- Many machines stuck in the memory OS after you changed a definition or script. Run `check`.
- The machine flips between stage 1 and the memory OS. `workflow repair` or `instance hold` stops the loop at the
  next memory OS pass. Then use Level 2.
- No new status and no SSM progress ten minutes after reboot. Treat as failed watch. If the memory OS does not
  appear after one `workflow repair`, stage 1, GRUB or the hardware may be broken. Use Level 0.

## The UI

> [!WARNING]
> The UI and its API are experimental. We provide them as a starter. They are tested in a browser against a fake AWS, not on
> real machines, and are not fully vetted. Try them in a test account first. An install wipes the OS disk you pick.

`ec2-install-boot ui --bucket BUCKET` serves a web page and a JSON API for what the commands do. It listens on
`127.0.0.1:8484` and nowhere else, and uses your AWS credentials for the bucket. There is no login.

The program listens on the loopback address of the container it runs in, and a port that `docker run` publishes does not
reach that address. The browser on your computer cannot reach it there. Take the program out of the `cli` image, as
shown under The CLI, and run it on your computer.

The pictures show made-up machines of `task ui-demo`.

![Machines](docs/images/machines.png)

The list shows the name, the instance ID, the status, the disks and what is pending. Machines are in the order of their names.

* **Online** means that EC2 runs the machine and its SSM agent answered in the last 10 minutes. **SSM 4m ago** below it is the time since that answer.
  The memory OS answers SSM too, so Online says nothing about the installed OS or its services. Other machines show **Stopped**,
  **SSM stale**, **SSM not registered** or a similar status.
* **Needs attention** marks a machine with a problem. The S3 map and `ec2-install-boot instance show ID` have the reason.
* **Disks** shows the last reported disk and the next one. Each OS disk shows the reported OS, **Empty** when nothing is installed, or **Unknown** when the report is missing or an install is pending. Hover over a disk to see its configured definition.
* **Pending** shows a hold, an install or a boot that waits, the preparation or work in progress.

Choose **S3 map** to see which machines share a role or a standby pool. A role like `teams/demo/app/web/`
links to its machines through membership. Each machine's files live under `instances/<instance id>/`.
Expand **Paths** to see the membership key, pending requests and definition references reported by the Go utility.
Click a row in the list or a machine name on the map to open one machine. Switching views keeps your filters.
**Pending requests only** filters the list. It never selects machines for an action.

![S3 map grouping the demo machines by role](docs/images/s3-map.png)

**Read one machine.** Open a machine to see what runs, what boots next and whether the installation was verified.

```text
keeper-01      i-example
Running        Rocky Linux 10   Disk 1 · Blue
Next boot      Disk 2 · Green
Installation   Verified

          [ Install ]   [ Boot ]

> Details
```

* **Running** is the OS that runs now. Without a fresh report and a fresh SSM ping it says **Unknown** and why.
* **Next boot** is there only when it differs from what runs, or while a request is not complete. During an install it is the disk that boots after it.
* **Pending install** names the disk that will be erased and the new OS. It stays there as long as the request is in S3, also on a stopped machine.
* **Installation** is [Verified, Mismatch or Unverified](#the-status). After a mismatch the page does not name the recorded OS as the running one.
* **Needs attention** marks a problem and gives no reason. It warns when a request that failed may still run, or a pending install may still erase its disk.
  `ec2-install-boot instance show ID` prints the reasons and the boot log.

**Details** starts closed. It shows disk 0 and each OS disk with the installed OS, the image and the installation ID. An arrow marks the
disk that runs. Disk 0 is always purple, disk 1 blue and disk 2 green. Hover an image to see its full reference. **Configured definition**
opens the definition of that disk. A change of a definition does not change what is installed.

The page reads the machine again by itself, every 3 seconds during a request and every 30 seconds otherwise.
The files of the machine are on the S3 map under **Paths**. The CLI shows their content, the resolved settings and the scripts.

**Teams, applications and roles.** Open **Teams** and press **Add team**. Open the team to add an application, and the
application to add a role with its shared definition. Each page adds one child to the parent that is open, and deletes
only what is empty. A role page also changes the default definition, after it shows the machines in scope.

**Standby.** Open **Standby** and use **Enroll from tags** for a new, clean launch.
The confirmation says if EC2 reboots the machine once. Open **Standby** again after the memory OS has reported.
On an **Unassigned · Ready** machine, use **Reserve** to change its pool or select an
**Application role** and press **Assign role**. Check the instance ID before confirming.

![Assigned machine before its first install](docs/images/standby-preparing.png)

When the card says **Assigned · Preparing**, open the machine and press **Install**. The first install is like every
other one, and the machine boots the disk when it is done.

**Two actions on one machine.** A machine page has **Install** and **Boot**. Both ask for the disk first, and no disk
is selected for you.

![One machine](docs/images/machine.png)

**Install** erases one disk, installs a shared definition there and boots that disk.

| OS disks | Running now | You can install on |
|---|---|---|
| 1 and 2 | disk 1 | disk 2 |
| 1 and 2 | disk 2 | disk 1 |
| 1 and 2 | the memory OS | disk 1 or disk 2 |
| 1 only | the memory OS or disk 1 | disk 1. The page warns again when it runs |

When nobody can tell which OS runs, Install is refused. Boot disk 0 first. The CLI does not have these limits.

![The install question](docs/images/install-confirm.png)

The dialog names the machine, the disk, the installed OS and the new one, as the Go utility reads them when you press
Continue. They can differ from the page behind it when somebody changed the definition or the machine. Cancel writes nothing. After you confirm, the
Go utility checks the machine again, writes the request and asks EC2 to reboot. If the machine changed since the
preview, nothing is written and you review a new preview. A confirmed request cannot be cancelled in the UI.

**Boot** installs nothing. Disk 0 is the memory OS with `hold`, and it stays there until you boot an OS. Disk 1 or 2 starts
the OS that is installed there and removes `hold`. The other disk still has its OS after an install, so booting it is the
rollback. Shared data on `/data` does not roll back.

On a standby machine, disk 0 replaces the standby hold with the emergency hold, and nobody can assign the machine any more.
The dialog warns about it. For an ordinary reboot that keeps the machine in standby, use EC2:
`aws ec2 reboot-instances --instance-ids ID`.

**Follow the request.** The page shows a request as in progress, failed or too late, from S3 and SSM. You can close the page
and open it again. While a request is in progress both buttons are off. A request that failed or took too long can leave
its install in S3, and the page then says that the disk may be wiped at the next boot. If EC2 refuses the reboot, the
request also stays in S3, and the page waits up to 10 minutes before it offers another action.

When an installed OS runs, the page asks it once per boot which installation it is, as `instance verify` does.
A verified installation says nothing about its services. They need their own check.

**Check** reads the whole bucket. Its page says **Checking…** until the answer is there, and you can leave it meanwhile.

**Everything else is in the CLI**: hold without a reboot, both disks at once, a reboot alone, settings of one disk, batches.
Open `#/machines?def=NAME` to find the machines that reference a definition.

![A definition](docs/images/definition.png)

Before saving a shared definition or changing a role's default definition, review the proposed settings
and the list of machines in scope. The list shows references or role membership at review time.
Disk overrides can still take precedence. The common `default` can supply missing values across the fleet.
The Go utility refuses a definition save if somebody else changed its file since you opened it.

![Scripts](docs/images/scripts.png)

The operator uploads, reads and deletes scripts, and sees which definition uses each one.

The user stories that `task ui-test` runs are in [docs/user-stories.md](docs/user-stories.md).

### HTTP API

The API lives under `/api` on the same loopback server. Reads return JSON from the matching `ec2-install-boot ... --json`
command. Writes return `{"output":"..."}` with the CLI lines. For a single instance reboot, Go also returns
`status_before_reboot` when S3 already had a status report.
Failures return `{"error":"...","output":"..."}` when the
CLI printed lines. When the command would continue with `--yes`, the status is `409` and `"need_yes": true` is set. A
definition or script changed since your read is `412`. Bad input is `400`. AWS errors are `502`. Invalid JSON is `400`.
Paths with no handler are `404`. An unknown `ACTION` on `POST /api/instances/ACTION` or
`POST /api/workflows/ID/ACTION` is `400`. The UI refuses another website and a Host other than `localhost` or
`127.0.0.1` with `403`.

**Reads**

| Method and path | What it returns |
|---|---|
| `GET /api/bucket` | Bucket name and region |
| `GET /api/version` | Build commit |
| `GET /api/check` | Findings JSON |
| `GET /api/instances` | All machines. `?definition=NAME` filters |
| `GET /api/instances/ID` | One machine, same fields as `instance show --json` |
| `GET /api/teams` | Array of teams with `TEAM`, `EXISTS`, `CREATED_AT` and `PROBLEM` |
| `GET /api/applications` | Array of applications with `APPLICATION` and the same fields |
| `GET /api/roles` | Array of application roles with `ROLE`, `ROLE_ID`, `DEFINITION` and `PROBLEM` |
| `GET /api/standby` | Array of all known IDs with `INSTANCE_ID`, `NAME`, `EC2_STATE`, `MEMBERSHIP`, `ROLE`, `ROLE_ID`, `POOL_TAG`, `ROLE_TAG`, `PROBLEM`, `USED` and booleans `ENROLLABLE`, `READY`, `PREPARING` |
| `GET /api/definitions` | Definition names |
| `GET /api/definitions/NAME` | Keys, sources and `ETAG` for edits |
| `GET /api/scripts` | Script names |
| `GET /api/scripts/NAME` | Body, `etag`, and `used_by` |
| `GET /api/workflows/ID` | Advice text from `workflow ID` |
| `GET /api/workflows/ID/watch` | One `workflow watch --once`. Body `{"code":N,"output":"..."}` where `0` done, `1` failed, `2` could not read, `3` not yet |

Use `DISK2_ATTACHED` to tell whether EC2 sees disk 2. `DISK2_SETTINGS_ACTIVE` tells you whether the Go utility
looks up settings for disk 2. Settings can remain in S3 after the operator detaches
the volume. A broken definition can also leave `DISK2_DEFINITION` empty while the volume is attached.

**Application roles and standby machines**

On the standby list, `USED` is true for a claimed ID, false for an unclaimed ID and `null` when the Go utility
cannot verify the claim. Only `ENROLLABLE: true` offers enrollment. The Go utility checks again on submission.

Instance list and show include `MEMBERSHIP`, `ROLE`, `ROLE_ID`, `USED` and `PREPARING`. If the Go utility cannot read membership, `USED` is `null`. See `ERRORS` for problems.
`ACTION_LIMIT` explains what membership and preparation do not allow now.
`DEFINITION_NAMES` lists the distinct definitions used by the disks and the verified role.
Use lowercase team/application/role paths. A pool starts with `unassigned` and may include the first one,
two or all three components of a role path.

| Method and path | JSON body |
|---|---|
| `POST /api/teams/create` | `{"team":"data"}` |
| `POST /api/teams/delete` | `{"team":"data","yes":true}` |
| `POST /api/applications/create` | `{"application":"data/db"}` |
| `POST /api/applications/delete` | `{"application":"data/db","yes":true}` |
| `POST /api/roles/create` | `{"role":"data/db/server","definition":"web"}` |
| `POST /api/roles/set` | `{"role":"data/db/server","definition":"web"}` |
| `POST /api/roles/delete` | `{"role":"data/db/server","yes":true}` |
| `POST /api/standby/enroll` | `{"id":"i-0abc123"}` |
| `POST /api/standby/reserve` | `{"id":"i-0abc123","pool":"unassigned/data/db"}` |
| `POST /api/standby/assign` | `{"role":"data/db/server","id":"i-0abc123"}` |

For the three standby actions, send the body above to preview the change. A `409` with
`"need_yes":true` includes a `confirmation` string. After approval, repeat the request with
`"yes":true` and the same `confirmation` string. Missing confirmation returns `400`.
If the move changes, the Go utility returns `412`. Preview again before approving.

Enrollment confirms a new, clean, trusted launch at the EC2 pool or role ID tag. The first enrollment also reboots the
machine once through EC2 when the memory OS reported before the standby hold. A `502` that says the machine is enrolled means that
only this reboot is not confirmed. Another enrollment does not reboot it.
Omit `id` for automatic assignment. If the Go utility selects a different instance
when you confirm, the approval no longer applies.

**Install and Boot of the machine page**

`GET /api/instances/ID` has `INSTALL_CHOICES` and `BOOT_CHOICES`, one entry per disk with `disk`, `refusal` and
`warning`. An empty `refusal` means that the disk is possible now.

| Method and path | JSON body |
|---|---|
| `POST /api/machines/ID/install` | `{"disk":"2","definition":"web"}` |
| `POST /api/machines/ID/boot` | `{"disk":"0"}`. Disk 0 sets `hold` |
| `POST /api/machines/ID/verify` | `{}`. Returns the fields of `instance verify --json` with status `200` for each result |

The first install or boot request writes nothing. It returns `409` with the preview, `"need_yes":true` and a
`confirmation`. Its `preview` object has the facts to show: `instance_id`, `name`, `disk`, `installed` (the image on the
disk now, `unknown` or empty), `active` (an install erases the running OS), `replacement` (the image of an install) and
`warning`. Repeat the body with `"yes":true` and the same `confirmation`. The Go utility checks the choice again
and returns `412` when any of these facts, the last report, the request files or the images changed. This includes disk 0. The
CLI commands `instance hold` and `workflow repair` need no preview. A `502` after the confirmation can mean that the request is
in S3 without a reboot.

**Instance settings and actions**

The UI does not use the routes below that write to an instance. They serve other clients.

For instance and workflow actions, a `409` with `"need_yes":true` may include a `confirmation` string.
After approval, repeat the same request with `"yes":true` and copy `confirmation` exactly when supplied.
Omit `confirmation` otherwise. On `412`, read the reason and request a fresh preview before approving again.

`PUT /api/instances` body: `{"ids":["i-0abc123"],"disk":"1","keys":{"STAGE2_IMAGE":"docker.io/org/app:v1"}}`. Omit
`disk` for disk 1. `DEFINITION` is allowed here only.

`POST /api/instances/ACTION` body fields: `ids` (required), `disk` (`install` and `boot` only), `boot` (`install` only,
`1` or `2`), `reboot` (install, boot, hold, clear-hold), `yes`, `confirmation`.

| Action | CLI equivalent |
|---|---|
| `install` | `instance install`. `disk` is `1`, `2`, or `1,2` |
| `boot` | `instance boot`. `disk` is `0`, `1`, or `2` |
| `hold` | `instance hold` |
| `clear-hold` | `instance clear-hold` |
| `reboot` | `instance reboot`. No S3 write |
| `forget` | `instance forget` |

After a reboot, poll `GET /api/instances/ID` until `PROGRESS` is no longer `pending`.

**Definitions and scripts**

`POST /api/definitions/NAME` creates with `{"keys":{"STAGE2_IMAGE":"docker.io/org/app:v1"}}`. `PUT` needs header
`If-Match` from the last `GET` field `ETAG`.
`DELETE` removes only `definitions/NAME/definition.env` for an unused definition. `PUT /api/scripts/NAME` takes the script as the raw body. `?yes=true` replaces
different content. Optional `If-Match` on put. `DELETE` removes an unused script.
The Go utility rejects script uploads and JSON settings requests over 1 MiB before writing.
Each setting value must fit on one line.

**Workflows on one machine**

`POST /api/workflows/ID/ACTION` where `ACTION` is `setup`, `deploy`, `boot`, `repair`, or `resume`. Body may include
`yes`, `confirmation`, `disk` (`boot` and `deploy`), `boot` (`deploy` only, boot disk after install), `definition` (`setup` and `deploy`).
Each POST is `workflow … --no-wait`. Then call watch every few seconds until the code is not `3`. `repair` does not take `yes`. `boot` requires `disk`.

Omit optional `disk`, `boot` and `definition` fields to use the command defaults. The API rejects an empty string
or JSON `null` for these fields. An empty string inside `keys` still removes a setting.

## The UI for a team

Not tested yet.

One small private EC2 server runs the UI, and each person reaches it through an SSM tunnel. The UI keeps its loopback address,
as today. The server needs no open port and no public address, when it can reach SSM, S3 and EC2. The checks of `check` and of
`instance install` also ask the image registry. Without a route to it they say `not checked` for the images.

1. Make an Amazon Linux 2023 instance on x86_64, with no public IP address and no inbound rule.
2. Give it a role with the operator rights from "IAM permissions", and `AmazonSSMManagedInstanceCore`. The role is what the UI uses.
3. Take the program out of the `cli` image, as under The CLI. On the server:

   ```
   sudo dnf install -y docker && sudo systemctl enable --now docker
   id=$(sudo docker create --platform linux/amd64 docker.io/config0/ec2-install-boot:cli) \
     && sudo docker cp "$id":/ec2-install-boot /usr/local/bin/ec2-install-boot && sudo docker rm "$id"
   ```

4. Write `/etc/systemd/system/ec2-install-boot-ui.service`:

   ```
   [Unit]
   Description=ec2-install-boot UI
   After=network-online.target
   Wants=network-online.target

   [Service]
   Environment=AWS_REGION=eu-west-1
   Environment=EC2_INSTALL_BOOT_BUCKET=my-bucket
   ExecStart=/usr/local/bin/ec2-install-boot ui --listen 127.0.0.1:8484
   DynamicUser=yes
   Restart=on-failure

   [Install]
   WantedBy=multi-user.target
   ```

   Then `sudo systemctl daemon-reload && sudo systemctl enable --now ec2-install-boot-ui`.

5. On your laptop, with the [Session Manager plugin](https://docs.aws.amazon.com/systems-manager/latest/userguide/session-manager-working-with-install-plugin.html):

   ```
   aws ssm start-session --target ID --document-name AWS-StartPortForwardingSession \
     --parameters portNumber=8484,localPortNumber=8484
   ```

   Open `http://localhost:8484`.

The policy of a person. It allows the one instance and the one document, and ending the own session. The condition makes SSM
check the document too, so that no shell can be started with this policy:

```
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": "ssm:StartSession",
      "Resource": [
        "arn:aws:ec2:REGION:ACCOUNT:instance/ID",
        "arn:aws:ssm:REGION::document/AWS-StartPortForwardingSession"
      ],
      "Condition": { "BoolIfExists": { "ssm:SessionDocumentAccessCheck": "true" } }
    },
    {
      "Effect": "Allow",
      "Action": ["ssm:TerminateSession", "ssmmessages:OpenDataChannel"],
      "Resource": "arn:aws:ssm:*:*:session/*",
      "Condition": { "StringEquals": { "ssm:resourceTag/aws:ssmmessages:session-id": "${aws:userid}" } }
    }
  ]
}
```

- AWS permissions decide who gets in.
- Everyone who gets in has the rights of the server: to install, to wipe an OS disk, to reboot, and to write scripts that run as root on the machines.
- It has to be a server. A Lambda function cannot be the target of the tunnel.

### With your own login

Not tested, and the company builds it. Put a proxy or API Gateway in front of the UI, with a custom Lambda authorizer that asks the
company's OAuth 2 server. Each action has its own path, so the authorizer can allow by method and path:

| Method and path | What it does |
|---|---|
| `GET /api/...` | Reads: the bucket, check, machines, teams, applications, roles, standby, definitions, scripts, workflow advice, one workflow watch |
| `POST /api/machines/ID/install`, `/boot`, `/verify` | The machine page of the UI. The machine is in the path. |
| `POST /api/teams/create`, `/delete`, `POST /api/applications/create`, `/delete` | Manage teams and applications |
| `POST /api/instances/install`, `/boot`, `/hold`, `/clear-hold`, `/reboot`, `/forget` | Instance writes. `install` and `boot` take `disk`. `reboot` changes no S3 object. `yes` and `reboot` are in the JSON body. |
| `POST /api/workflows/ID/setup`, `/deploy`, `/boot`, `/repair`, `/resume` | One workflow on one machine. Each is `--no-wait`. `deploy` and `boot` take `disk`. |
| `POST /api/roles/create`, `/set`, `/delete` | Manage application roles |
| `POST /api/standby/enroll`, `/reserve`, `/assign` | Change membership |
| `PUT /api/instances` | Per-disk settings on machines |
| `POST /api/definitions/NAME`, `PUT`, `DELETE` | Create, change and delete a definition |
| `PUT /api/scripts/NAME`, `DELETE` | Upload, replace and delete a script |

Its limits:

- The roles, pools, machine IDs, `reboot` and `yes` are in the JSON body, which an authorizer does not see. It cannot allow some machines only, and it cannot refuse `yes`.
- The UI has no login and no session. The company provides the login page and the session.
- The UI answers only on its loopback address, and only to the Host `localhost` or `127.0.0.1`. A proxy on the same server must stand
  before it and send that Host. It must also remove the `Origin` header or set it to the same value, because the UI refuses a
  change that comes from another origin.

A company that wants rules per machine writes its own API on S3, as "Use your own tool" says.

## The CLI

### Install from Docker Hub

Run the following block in a terminal on Linux or Apple silicon macOS. Docker downloads one
Linux image containing all three programs. Docker creates a stopped container and copies out
the program for your laptop. The CLI prints its build commit and help locally before installation.
The commands leave any existing copy in place.

```sh
sh <<'INSTALL'
set -eu
case "$(uname -s)/$(uname -m)" in
  Linux/x86_64)  src=/ec2-install-boot ;;
  Linux/aarch64) src=/ec2-install-boot-linux-arm64 ;;
  Darwin/arm64)  src=/ec2-install-boot-darwin-arm64 ;;
  *) echo "Unsupported OS or CPU" >&2; exit 1 ;;
esac

bin="$HOME/.local/bin"
mkdir -p "$bin"
tmp=$(mktemp -d "$bin/.eib.XXXXXXXX")
cleanup() {
  rm -rf "$tmp"
  if [ -n "${id:-}" ]; then docker rm "$id" >/dev/null; fi
}
id=
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
docker pull --platform linux/amd64 docker.io/config0/ec2-install-boot:cli
id=$(docker create --platform linux/amd64 docker.io/config0/ec2-install-boot:cli)
cli="$tmp/ec2-install-boot"
docker cp "$id:$src" "$cli"
chmod 755 "$cli"
"$cli" version
"$cli" --help
ln "$cli" "$bin/"
INSTALL
```

After a successful install, run `export PATH="$HOME/.local/bin:$PATH"` in your shell.
Add the same line to your shell profile for future terminals. Check the selected copy with
`command -v ec2-install-boot`.

### Use the CLI with AWS

The local checks end above. Before connecting to AWS, match the CLI revision to the boot volume.
The `cli` tag moves. For a specific AMI, use its `<commit>-cli` tag in both Docker commands.

Substitute your configured AWS profile, region and bucket. The first command after the exports
lists instances. The second starts [the UI](#the-ui) with the same AWS permissions.

```sh
export AWS_PROFILE=my-profile AWS_REGION=eu-west-1
export EC2_INSTALL_BOOT_BUCKET=my-bucket
ec2-install-boot instance list
ec2-install-boot ui
```

Open <http://127.0.0.1:8484/> on the laptop. Press Ctrl+C in the terminal to stop the UI.

### Other ways to run the CLI

On Linux, `just install` **builds from source** in a checkout with Git, `just`, `task` and Docker.
It runs `task ui-bin` and installs the CLI with the UI as `~/.local/bin/ec2-install-boot`.
To choose another directory, run `just install /tmp/dir`.
If you already ran `task build`, you can use `out/ec2-install-boot` directly.

On Linux x86_64 you can also extract the CLI with [crane](https://github.com/google/go-containerregistry/tree/main/cmd/crane) in place of Docker:

```
crane export docker.io/config0/ec2-install-boot:cli - | tar -xf - ec2-install-boot
```

The image also runs by itself. It sees no files of yours, so an AWS profile and `script set` need the program above:

```
docker run --rm -e AWS_ACCESS_KEY_ID -e AWS_SECRET_ACCESS_KEY -e AWS_SESSION_TOKEN -e AWS_REGION \
  -e EC2_INSTALL_BOOT_BUCKET docker.io/config0/ec2-install-boot:cli instance list
```

```
usage: ec2-install-boot COMMAND [--bucket BUCKET]

The bucket can also come from EC2_INSTALL_BOOT_BUCKET, the region and the credentials from the usual AWS
settings, such as AWS_REGION and AWS_PROFILE. COMMAND --help prints the lines of one command.
--reboot reboots each instance with EC2 after its file is written.
--yes goes on after a warning. Without it, a command that needs it prints the warning and stops.
LIST names scripts, with commas and no spaces: 10-disk.sh,50-install.sh. They run sorted by name.

  check [--json]
      Read the whole bucket, EC2 and the registries, and print each mistake and what to do.
      Exit 1 when there is an error.
  definition list [--json]
  definition show NAME [--json]
      Each key an instance with this definition gets, and the file it comes from.
  definition create NAME [--stage0-scripts LIST] [--stage2-scripts LIST] [--stage1-image IMAGE] [--stage2-image IMAGE] [--transition switchroot|kexec] [--kernel-options LINE]
  definition set NAME [--stage0-scripts LIST] [--stage2-scripts LIST] [--stage1-image IMAGE] [--stage2-image IMAGE] [--transition switchroot|kexec] [--kernel-options LINE]
      Change the keys given and keep the others. An empty value removes a key: --transition=
  definition delete NAME
      Refused while an instance uses it.
  team list [--json]
      EXISTS is no for a path that roles use and that has no .created_at.
  team create TEAM
      Write teams/TEAM/.created_at. An empty team stays until you delete it.
  team delete TEAM [--yes]
      Refused while the team has an application.
  application list [--json]
  application create TEAM/APPLICATION
      The team must exist.
  application delete TEAM/APPLICATION [--yes]
      Refused while the application has a role.
  role list [--json]
  role create ROLE --definition NAME
      ROLE is a lowercase team/application/role path. NAME is a shared definition. The application must exist.
      Run it again to finish a role that lacks its ID or its definition.
  role set ROLE --definition NAME
  role delete ROLE [--yes]
  standby list [--json]
      Show membership and readiness for every known instance.
  standby enroll ID [--yes]
      Use the EC2 pool or role ID tag. --yes confirms a new, clean, trusted launch.
      Reboots it once through EC2 when the memory OS reported before the standby hold.
  standby reserve ID POOL [--yes]
      POOL is unassigned, optionally followed by /team, /team/application or /team/application/role.
  standby assign ROLE [--id ID] [--yes]
      Without --id the Go utility selects a matching standby instance.
  script list [--json]
  script show NAME
      The script itself, on stdout.
  script set NAME FILE [--yes]
      Upload FILE as scripts/NAME, for STAGE0_SCRIPTS and STAGE2_SCRIPTS. --yes replaces a script with other content.
      The memory OS uses the new script at the next install of each disk that names it.
  script delete NAME
      Refused while a definition or an instance names it.
  instance list [--definition NAME] [--ids] [--json]
      The instances of this bucket, where each one is, and what is wrong with it.
      --definition: only those that use NAME. --ids: only the IDs of those that run.
  instance show ID [--json]
      What is set, where each key comes from, where the instance is and what its next boot does.
  instance set ID... [--disk 1|2] [--definition NAME] [--stage0-scripts LIST] [--stage2-scripts LIST] [--stage1-image IMAGE] [--stage2-image IMAGE] [--transition switchroot|kexec] [--kernel-options LINE]
      Change the keys given for these instances only. An empty value removes a key.
  instance boot ID... --disk 0|1|2 [--reboot] [--yes]
      Boot the selected disk next and cancel any waiting install.
  instance install ID... --disk 1|2|1,2 [--boot 1|2] [--reboot] [--yes]
      Wipe the selected OS disk or disks and install stage 1 and stage 2 from their definitions.
      Without --boot the machine stays in the memory OS after the install.
  instance hold ID... [--reboot] [--yes]
      The next boot stays in stage 0, with SSM, and touches no disk.
  instance clear-hold ID... [--reboot] [--yes]
  instance reboot ID... [--yes]
  instance verify ID [--json]
      Read /etc/ec2-install-boot.json in the OS that runs, through SSM, and compare it with diskN/installed.json.
      Fails unless they are the same. It does not check the services of the OS.
  instance forget ID...
      Delete the folder of an instance that EC2 shows as terminated. It does not terminate anything.
  workflow ID
      What runs now, what is on each disk, and the workflow commands that make sense now.
  workflow setup ID [--definition NAME] [--yes] [--no-wait]
      Install on every attached OS disk and boot disk 1.
  workflow boot ID --disk 0|1|2 [--yes] [--no-wait]
      Boot the selected disk and cancel any pending install.
  workflow deploy ID [--disk 1|2] [--definition NAME] [--boot 1|2] [--yes] [--no-wait]
      Install on the selected disk. By default use the inactive disk, or disk 1 if it is the only OS disk.
      Boot the newly installed OS unless --boot specifies a different disk.
  workflow repair ID [--no-wait]
      Set hold and reboot into the memory OS without touching either OS disk.
  workflow resume ID [--yes] [--no-wait]
      Clear hold and follow the request in S3. Use this to retry a failed install.
  workflow watch ID [--once]
      Follow a machine that is on its way.
      With --once, exit 0 done, 1 failed, 2 could not look, 3 not yet.
  version
      The commit this program was built from.
  ui [--listen 127.0.0.1:8484]
      Serve the UI and the JSON API on this computer, on a loopback address.

On the instance, with the bucket from its tags:

  self show
      What S3 says about this instance, for the boot scripts.
  self get KEY
      Write an object of the bucket to stdout.
  self delete KEY
      Delete a bucket object except protected membership, role, preparation, use and lock keys.
  self installation disk1|disk2 INSTALL_ID
      Write the identity in diskN/install to stdout. Fail when the request has another ID.
  self installed disk1|disk2 FILE
      Write FILE as diskN/installed.json after the install is complete.
  self status runs|stays|starts [BOOT DISK1 DISK2]
      Write instances/<id>/status, with the last lines of the boot service.
  self boot disk1|disk2
      Remove the other boot/ files and write this one.
  lookup IMAGE...
      Fail when a registry does not have one of the images.
  export IMAGE
      Write the files of an OCI image to stdout, as tar.
```

### Install on one disk

Use [paired commit tags](#stage-1-and-stage-2-images) from a build that supports both OS disks.
Set `COMMIT` to the full Rocky image build revision. The example assumes disk 1 is running and
disk 2 can be erased. Inspect the resolved settings before requesting the install.

```sh
export EC2_INSTALL_BOOT_BUCKET=my-bucket AWS_REGION=eu-west-1
: "${COMMIT:?Set COMMIT to the Rocky image build revision}"
ec2-install-boot definition create web-v42 \
  --stage1-image "docker.io/config0/ec2-boot-image-rocky:${COMMIT}-10-stage1" \
  --stage2-image "docker.io/config0/ec2-boot-image-rocky:${COMMIT}-10-stage2"
ec2-install-boot instance set i-0abc123 --disk 2 --definition web-v42
ec2-install-boot instance show i-0abc123
```

The next command requests a wipe of disk 2, then boots it. Without `--reboot`, the request waits
for the next reboot. Without `--boot`, the memory OS stays after the install.

```sh
ec2-install-boot instance install i-0abc123 --disk 2 --boot 2 --reboot
ec2-install-boot workflow watch i-0abc123
```

- `instance set` defaults to disk 1 and keeps overrides you did not change. Check the source of each
  setting in `instance show`. A workflow's `--definition` replaces all overrides on the target disk.
- `instance boot` and `instance install` replace the whole request, including any hold and pending
  installs on either disk. Use `instance boot ID --disk 0` to cancel pending installs and select memory.
- `instance hold` writes the hold before consulting EC2. `instance clear-hold` validates what will run
  and removes only the hold. `instance reboot` leaves the request unchanged.
- Confirm a pending install before clearing hold or rebooting into it. The CLI also asks for `--yes`
  before overwriting a running OS or rebooting a held instance with `instance reboot`.
  Confirmation cannot override an invalid request.
- `instance forget` deletes the entire S3 prefix for an instance that EC2 reports as terminated.
  An unknown ID is insufficient. The Go utility keeps `used/<id>` and never terminates an instance.
- `check` exits successfully if the only findings are warnings. Settings changes can leave a request
  invalid. If the CLI says a change is already written, inspect the affected instances before rebooting.

### Fleet rollout

Use `ec2-install-boot instance list --definition web-v41 --ids` to find running instances that use the
definition on **either** OS disk. Check which disk runs on every machine before choosing a target.
Roll out only a pair that [passed staging](#nuke-and-redo), and start with one production machine.
Check [status](#the-status), the latest SSM ping and application health before continuing.

Batch installs require `--yes`. The CLI checks the batch before starting, then writes and reboots one
machine at a time. An error partway through leaves earlier changes in place. Inspect each request before
retrying. Avoid overlapping writers.

- The memory OS stores `TRANSITION` on disk 0 during installation. Reinstall the target disk to change it.
- Script and image changes apply at the next install of each affected disk. `script delete` refuses
  to remove a script still named in a definition or instance file.
- Set both image keys in the same file and use matching, immutable versions. For large fleets consider
  private ECR to avoid shared registry pull limits.
- Filesystem labels identify install targets only. Moving a volume does not transfer ownership.

## Build and test

Follow the [AWS test plan](docs/aws-test-plan.md) to check a release on a disposable EC2 instance.

The installer and [memory OS](https://github.com/config0/ec2-memory-os) must agree on the GRUB layout.
Until the matching memory OS is published, run `task local-images` in its two-disk checkout immediately
before `task build` here. This builds the local `config0/ec2-memory-os:latest` and `:pack` tags used by
Docker. Use a disposable runner or preserve any existing local tags first. Inspect the actual GRUB file
in the built disk before testing.

```sh
task build
debugfs -R 'cat /grub/grub.cfg' 'out/disk.raw?offset=1048576'
CASES="6 22 23 24 25" task qemu
```

The GRUB file should include both `eib.disk=1` and `eib.disk=2`. QEMU needs KVM.
Case 6 tests deploy and rollback with shared data. Cases 22 through 25 cover setup and repair,
partial failure, a missing second image and a missing OS. Cases 2a, 2b and 2c boot each OS pair
and verify recovery on hold. Before release, repeat the [hold check](docs/aws-test-plan.md#repair-resume-and-inspect-the-ui) with each exact candidate image pair.

```
task build   # writes out/vmlinuz, out/initrd.img, out/disk.raw (memory OS, no GRUB selection) and out/ec2-install-boot
task test    # runs the unit tests, tries the image of the CLI, then boots disk.raw in QEMU through the
             # three stages, with a fake of the metadata service, S3, EC2 and SSM, and a registry
task unit    # the unit tests: every command of the CLI against that same fake
task ui-demo # the UI on 127.0.0.1:8484 with sample machines. The fake AWS and Docker Hub run in the container
task ui-test # clicks through the UI in Chromium, in Docker, against the demo, and writes pictures to out/ui
task fmt     # formats the Go files with gofmt
CASES="2 11" task qemu     # only some of the QEMU cases, by number (see test/boot.sh)
task stage1 BASE="docker.io/config0/ec2-boot-image-rocky:${COMMIT}-10" TAG=my-stage1   # a stage 1 image
```

The QEMU test builds stage 1 of Ubuntu, Rocky 9 and Rocky 10 from boot images pinned by commit tag in the
Taskfile, and installs the same images as stage 2, pulled from Docker Hub by the instance itself. It drives the
machines with the CLI, and compares what `instance show` says about the next boot with what the machine does.
Fake AWS checks the object paths allowed for each role. Real IAM policies require separate validation.

On pull requests and pushes to `main`, GitHub Actions builds the memory OS, disk and CLI in parallel
with the Go and disk selection tests and workflow lint. GitHub Actions caches compiled Go packages
between runs. Each build links the commit into the CLI used by the operator and the memory OS.

GitHub Actions compares the pull request base with the merge commit, or the commits before and after
a push. It adds the extensive tests for changes to the boot stages, shared boot scripts, backend Go
code or dependencies, Dockerfiles, boot tests, the example image, the Taskfile or the workflow.
Changes limited to the UI or documentation need only the routine checks. GitHub Actions runs the
extensive tests if the comparison fails or if it cannot confirm the previous push to `main` passed.

For a manual run, open **Actions**, select **build** and choose **Run workflow**.
With **Build only**, GitHub Actions tries the CLI image and saves the boot files and CLI as artifacts.
It skips the test suite. With **Extensive tests**, GitHub Actions runs all checks, including the
example kernel comparison, Chromium and every QEMU case. Two QEMU
runners take alternate cases, with four machines at a time on each. QEMU boots the disk from the
disk image. The browser and boot tests use the CLI extracted from the CLI image.

The final `build` check requires every job selected for the pull request or push to pass. Only a
push to `main` publishes the three images from the same run to Docker Hub after the check passes.
Manual runs use a separate queue and never publish.

| Tag | What |
|---|---|
| `latest`, `<commit>` | stage 0 as an OCI image |
| `disk`, `<commit>-disk` | `vmlinuz`, `initrd.img` and `disk.raw` alone |
| `cli`, `<commit>-cli` | the CLI |

To copy a public image into a private ECR repository, with Docker and AWS credentials in the environment:

```
task copy-to-ecr SRC=docker.io/config0/ec2-boot-image-ubuntu:latest DST=<account>.dkr.ecr.<region>.amazonaws.com/<repository>:latest
task big-to-ecr SRC=... DST=...   # the same with 3 GB of random data added, to test an image larger than the RAM
task cli -- instance show i-0abc123   # runs out/ec2-install-boot
```

## Make the AMI

Use only a boot image built for the two-disk layout. The following steps create AWS resources. You can run `task ami` on a computer with Docker, `task` and
AWS credentials, or use the sample in [examples/ami](examples/ami/).

On a computer:

```
# From the matching checkout after task build, with AWS credentials configured
export AWS_DEFAULT_REGION=ap-northeast-1
task ami DISK=out/disk.raw
```

`task ami` takes `disk.raw` from `docker.io/config0/ec2-install-boot:disk`, with Packer in Docker. `DISK` picks
another: `DISK=docker.io/config0/ec2-install-boot:<commit>-disk` or the local build `DISK=out/disk.raw`. `NAME`
(default `ec2-install-boot`) begins the AMI name and is the value of the tag `project`.

The AMI is private, in the account and region of the credentials. The region needs a default VPC. Every run makes a new AMI and its snapshot, and they stay until you delete them. Packer starts a `t3.micro` Ubuntu instance
with SSH open to the public IP of this machine only. It writes `disk.raw` onto a new 2 GB volume, registers the
snapshot of that volume, and deletes the instance, its key pair and its security group. The AMI is x86_64,
HVM, with ENA and boot mode `legacy-bios`. Its disks are deleted when the instance terminates:

- `/dev/xvda`: disk 0, 2 GB gp3, from `disk.raw`: GRUB and the memory OS, with no stage 1 selection.
- `/dev/sdb`: disk 1, 8 GB gp3, empty.

Stage 0 comes only with the AMI: an install never changes it. For a new stage 0, make a new AMI and launch new machines
from it. When the memory OS writes status, `STATUS_COMMIT` identifies its build if a version was supplied.

### Sample GitHub Action

Copy [examples/ami](examples/ami/) into your AMI repository (the workflow, `policy.json` and `trust.json`). Then:

1. In IAM, create an OIDC identity provider for `token.actions.githubusercontent.com` with the audience `sts.amazonaws.com`, if you do not have one.
2. Create a role that trusts your repository with [trust.json](examples/ami/trust.json) (replace `ACCOUNT_ID`, `ORG`, `OWNER_ID`, `REPO` and `REPO_ID`; `gh api repos/ORG/REPO --jq '"\(.owner.id) \(.id)"'` prints both ids).
3. Attach [policy.json](examples/ami/policy.json) to that role for the EC2 rights Packer needs with `amazon-ebssurrogate`.
4. Set the repository variable `AWS_ROLE_ARN` to that role.
5. Run the workflow manually, pick the region, and leave the default ec2-install-boot commit or enter the full commit SHA of a published build.

The rights in `policy.json` were tried with a temporary session limited to exactly that policy, running `task ami` in one region. The sample workflow itself has not run on GitHub. The build workflow of this repository does not make an AMI.

## Proven and not proven

The two-disk tests use QEMU with fake metadata, S3, EC2 and SSM. They cover Ubuntu 26.04, Rocky 9 and
Rocky 10, including OS installation, switch root, networking and return to the memory OS on hold.
The installer suite also exercises kexec, rollback with shared data, interrupted installs, registry and
S3 outages, and a refused switch root. If PID 1 accepts a switch and then fails, automatic recovery is
not guaranteed.

EBS name selection for blank disks is tested with fixtures. QEMU uses a labelled second OS disk.
The earlier single-OS layout ran on a `t3.small` in ap-northeast-1 on 2026-12-25, including ENA, private
ECR and SSM Run Command. Those results do not establish that the two-disk layout works on EC2.
Real IAM policies, a new AMI, live SSM sessions and long-running workloads still need validation.
These tests do not replace [your own proof in dev and staging](#nuke-and-redo).

License: Apache License 2.0, see [LICENSE](LICENSE).
