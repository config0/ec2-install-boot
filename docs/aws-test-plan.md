# Test a release on EC2

Use one disposable x86 Nitro instance to install Ubuntu 26.04, enter the memory OS for repair and resume Ubuntu. Add a second OS disk at launch to test Rocky 9 and rollback. Shared data is optional.

**Want to try it without an AWS account?** Run `task unit` and `task ui-test` with Docker and Task. On Linux amd64 with KVM, use [Build and test](../README.md#build-and-test) for the QEMU boots. The [installer release checks](https://github.com/config0/ec2-install-boot/actions/runs/52221346468) used simulated AWS services. The [earlier EC2 run](../README.md#proven-and-not-proven) used another layout.

**For a live test**, follow the steps below in order. A passing run checks real IAM permissions, blank EBS selection, networking, Session Manager access and recovery for the configuration you tested.

| Path | What you should see |
|---|---|
| [One OS disk](#enroll-once-and-prove-readiness) | Standby, assignment, install in memory, then Ubuntu on disk 1 |
| [Optional second OS disk](#optional-deploy-and-rollback) | Rocky on disk 2, then the original Ubuntu installation on disk 1 |
| [Both paths](#repair-resume-and-inspect-the-ui) | Repair in memory, resume Ubuntu, UI and API agree with the CLI |
| [Every run](#clean-up-and-report) | Remove the lab even if a step failed |

**Use an isolated test account.** Installs erase whole volumes. Use only fresh disks, a new private bucket and one operator. [Estimate costs](https://calculator.aws/) for two EC2 launches including the temporary builder, EBS, snapshots, public IPv4, S3, traffic and any NAT gateway. Clean up even after failure.

Run one command at a time. Stay in the same operator shell except where a step opens a guest session. Stop on unexpected errors, wrong identity, ambiguous disks, unexpected requests or stale evidence. For this lab, stop after 15 minutes without progress or on any workflow failure. Inspect EC2 checks, `STATUS_LOG` from `instance show` and, in the memory OS, `sudo journalctl -u ec2-install-boot.service`. Never retry a wipe blindly, add `--yes` to bypass a failure or delete a claim to retry. A hold cannot undo a wipe already in progress.

## Prepare access

Use Bash on Linux amd64 in the repository root with Git, Docker, [Task](https://taskfile.dev/), AWS CLI v2, the [Session Manager plugin](https://docs.aws.amazon.com/systems-manager/latest/userguide/session-manager-working-with-install-plugin.html), curl and a browser. Use a clean shell with standard AWS endpoints. Keep credentials and raw results private.

* The **AMI builder** needs [Packer permissions](../examples/ami/policy.json) and temporary environment credentials for Packer to discover Ubuntu and networking, create, tag and remove instances, volumes, keys and security groups, and create snapshots and register images. Use a region with a default VPC, public subnet and SSH reachable from your public IP. Packer opens SSH to that IP.
* The **operator** needs the [operator permissions](../README.md#iam-permissions), including SSM discovery and session access. Require [conditional creation](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes-enforce.html) for `used/*`. Never allow the operator to delete those objects. Use a test administrator for bucket setup, IAM, passing the instance role, launch and final teardown.
* The **instance** needs a dedicated EC2 role and instance profile. Attach AmazonSSMManagedInstanceCore now. Add the scoped S3 policy after launch. The application role created below grants no AWS rights.

## Pin the CLI and AMI

Use a fresh [checkout of the installer release](https://github.com/config0/ec2-install-boot/tree/03547f879326a0c3e18daf83e8bf8bff21a1aea8) for the commands. Keep the guide open separately. The examples use the published [Ubuntu](https://github.com/config0/ec2-boot-image-ubuntu/actions/runs/52221351626) and [Rocky](https://github.com/config0/ec2-boot-image-rocky/actions/runs/52221355512) pairs.

For a release check, substitute the exact candidate stage 1 and stage 2 images in the definitions below.
Record both immutable image references. Test each pair together, including the hold check from its own stage 1.

Export the builder's temporary `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and `AWS_SESSION_TOKEN` through your credential manager. Task passes those variables and `AWS_DEFAULT_REGION` into Docker. A profile alone will not reach Packer.

```bash
read -rp 'Test region: ' AWS_REGION
export AWS_REGION AWS_DEFAULT_REGION="${AWS_REGION:?}" AWS_PAGER=''
aws sts get-caller-identity
aws configure list
release=03547f879326a0c3e18daf83e8bf8bff21a1aea8
git rev-parse HEAD
base=docker.io/config0/ec2-install-boot:$release
ubuntu=docker.io/config0/ec2-boot-image-ubuntu:b3805628ae4bcab9a455558e476919229d1515a0
rocky=docker.io/config0/ec2-boot-image-rocky:4586f242f9df782e5c652aaed2f4fa628fbdd677-9
bin=$(mktemp -d)
docker pull "$base-cli"
cid=$(docker create --platform linux/amd64 "$base-cli")
docker cp "$cid":/ec2-install-boot "$bin/"
docker rm "$cid"
eib="$bin/ec2-install-boot"
"$eib" version
```

Compare the account and role with the intended sandbox and the region with the console. Repeat both AWS checks after every credential change. Require both the checkout and the CLI version to match `$release`. Use the published disk from the same commit.

```bash
task ami DISK="$base-disk" NAME=eib-test
```

Record the new private AMI and root snapshot privately. Check the [AMI mappings](../README.md#make-the-ami) and confirm Packer removed the temporary t3.micro and SSH resources.

## Set up the bucket and launch

In the S3 console create a new general purpose bucket in the same region. Keep all public access blocked, ACLs disabled and default SSE-S3 encryption. [Enable versioning](https://docs.aws.amazon.com/AmazonS3/latest/userguide/manage-versioning-examples.html) and wait 15 minutes before the first write. Switch to operator credentials, replacing all builder variables. Include `s3:GetBucketLocation` for the location check. Verify the owner, region and empty listing before writing. A null location means us-east-1.

```bash
read -rp 'New bucket name: ' EC2_INSTALL_BOOT_BUCKET
export EC2_INSTALL_BOOT_BUCKET
bucket=${EC2_INSTALL_BOOT_BUCKET:?}
account=$(aws sts get-caller-identity --query Account --output text)
aws s3api get-bucket-location --bucket "$bucket" --expected-bucket-owner "$account"
aws s3api list-objects-v2 --bucket "$bucket" --max-keys 1
```

Require the correct region and zero keys. Create the Ubuntu definition and application role before launch.

```bash
"$eib" definition create ubuntu --stage1-image "$ubuntu-stage1" --stage2-image "$ubuntu-stage2"
"$eib" team create ops
"$eib" application create ops/web
"$eib" role create ops/web/server --definition ubuntu
"$eib" role list
```

In the EC2 console launch **one** t3.small or larger compatible Nitro instance from the recorded AMI. Use the dedicated profile, no inbound rules, no key pair and no user data. Provide DNS and outbound HTTPS to S3, [SSM and its messaging endpoints](https://docs.aws.amazon.com/systems-manager/latest/userguide/setup-create-vpc.html), Docker Hub authentication, registry and layer hosts. Use public IPv4 with an internet gateway or working NAT. Allow metadata and Amazon Time Sync access.

* Enable the metadata endpoint, require IMDSv2 and [enable instance tags in metadata](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/work-with-tags-in-IMDS.html). Set instance tag `ec2-install-boot-bucket` to the bucket name and `ec2-install-boot-pool` to `unassigned/ops/web`. Omit the role ID tag.
* Keep the 2 GiB boot volume at /dev/xvda and blank 8 GiB disk 1 at /dev/sdb. For rollback add a blank 8 GiB gp3 disk 2 at /dev/sdc. For shared data add a separate blank gp3 volume at /dev/sdf. Enable deletion on termination for every test volume. Record each volume ID and mapping.

```bash
read -rp 'New EC2 instance ID: ' id
aws ec2 wait instance-running --instance-ids "${id:?}"
aws ec2 describe-instances --instance-ids "$id" --query 'Reservations[].Instances[].[ImageId,State.Name,IamInstanceProfile,MetadataOptions,Tags,BlockDeviceMappings]'
```

Verify every field. As administrator apply the [instance permission table](../README.md#iam-permissions) to the guest role using the new bucket and **actual instance ID** in every instance and used path. Include the listed prefixes and exact claim read. Allow writes only for status and boot selection and deletes only for the listed requests. Never grant membership, hold, prepare or claim writes. Initial S3 failures before policy attachment are expected.

If the memory OS later gets AccessDenied for a missing `used/<id>` or settings object, check [how S3 handles missing keys](https://docs.aws.amazon.com/AmazonS3/latest/API/API_GetObject.html) and the role's `s3:ListBucket` conditions. Do not create placeholder objects.

## Enroll once and prove readiness

Return to the verified operator identity. Enroll only the trusted new launch. Leave the standby hold intact. Wait until the IAM changes have propagated before you enroll. If the memory OS already reported, enrollment reboots the machine once through EC2, so that it reads the hold and reports again.

```bash
"$eib" standby enroll "$id" --yes
```

Repeat the reads until ready. Check S3 timestamps in the same listing. If the memory OS could not write
its first report before the instance policy was attached, enrollment may have found no report and skipped
the reboot. Once the policy is effective, if the first boot has finished and the report is still missing,
leave the standby hold intact and run `aws ec2 reboot-instances --instance-ids "$id"` once.

```bash
"$eib" standby list --json
"$eib" instance show "$id"
aws s3api list-objects-v2 --bucket "$bucket" --prefix "instances/$id/" --query 'Contents[].[Key,LastModified]'
```

Require running, one matching pool, no claim, READY true, standby hold and a newer status showing `stays` on disk0 with both images empty. Expect no selected OS, pending work or overrides. A held report skips disk inspection. Open a fresh session from the operator shell.

```bash
aws ssm start-session --target "$id"
```

In the guest run the following checks. [Match serials to EBS IDs](https://docs.aws.amazon.com/ebs/latest/userguide/identify-nvme-ebs-device.html) ignoring the hyphen. Require BOOT_CTRL and confirm each new nonboot volume has no signatures with `sudo wipefs --no-act DEVICE` using its verified path. Never infer disk order from NVMe numbers.

```bash
cat /etc/os-release
findmnt -no SOURCE,FSTYPE /
lsblk -o NAME,SERIAL,SIZE,FSTYPE,LABEL,MOUNTPOINT
```

For optional shared data only, enter the EBS ID recorded for `/dev/sdf` in EC2 and its **whole disk** path in Linux. Run in guest Bash after verifying the disk is blank. Formatting destroys data.

```bash
read -rp 'Verified blank data device path: ' data
read -rp 'EBS volume ID for /dev/sdf only: ' data_id
if [[ $data_id == vol-?* && $(lsblk -dnro SERIAL "${data:?}") == "${data_id/-/}" &&
      $(lsblk -nro TYPE "$data") == disk ]] &&
   signatures=$(sudo wipefs --no-act --noheadings --output TYPE "$data") &&
   [[ -z $signatures ]]; then
    sudo mkfs.ext4 -L PERSISTENT -O ^orphan_file,^metadata_csum_seed "$data"
else
    echo 'STOP. Verify the blank data disk and its EBS ID.' >&2
fi
```

Exit the session. Assign once and inspect the result.

```bash
"$eib" standby assign ops/web/server --id "$id" --yes
"$eib" standby list --json
"$eib" instance show "$id"
```

Require the assigned role, USED and PREPARING true, READY false, hold and Ubuntu settings for disk 1. Verify the keys independently in the S3 console.

```text
<bucket>/
├── used/<id>
└── instances/<id>/
    ├── assigned/ops/web/server
    ├── hold
    ├── prepare
    └── status
```

The `unassigned/ops/web` key must be gone. After every reboot, verify the assignment and claim are still present even though the EC2 pool tag remains unchanged.

Check the [first boot safeguard](standby-membership-design.md#first-install) without requesting a reboot.

```bash
"$eib" instance boot "$id" --disk 1
```

Expect nonzero exit because disk 1 has no completed install. Repeat only `standby list` and `instance show` and require unchanged hold, prepare and requests. If the command succeeds or fails for an unrelated reason, stop without rebooting.

## Install and verify Ubuntu

Only after the expected refusal, wipe disk 1 and boot it with one request.

```bash
"$eib" workflow deploy "$id" --disk 1
"$eib" instance show "$id"
"$eib" instance verify "$id"
aws ssm start-session --target "$id"
```

Repeat the S3 listing from enrollment. The instance is now assigned and will no longer be READY. Require `disk1/installed.json` with the pinned Ubuntu images, hold gone and no install or nextboot markers. `instance verify` must say `verified` with the same installation ID. `prepare` stays until the next request of the Go utility.

Require a fresh `starts`, current and requested disk1, in sync and no pending work. Stage 1 reports before handoff. An SSM ping alone cannot prove stage 2 started. Repeat only the three read commands (`cat`, `findmnt` and `lsblk`) in a new session after every boot. Require Ubuntu 26.04 and root on the volume labelled DISK1. Record the filesystem UUID with `lsblk -f`. Create proof once on Ubuntu.

```bash
date -u | sudo tee /var/tmp/eib-ubuntu-proof
```

Only if testing shared data, verify `findmnt /data` shows the PERSISTENT volume before writing. Otherwise skip the next block.

```bash
findmnt /data && date -u | sudo tee /data/eib-proof
```

Record the proof values privately and exit the session.

## Optional deploy and rollback

Skip the entire section without a verified blank disk 2. Confirm Ubuntu still runs on disk 1 and `instance show` reports `DISK2_ATTACHED` before deploying. The memory OS will erase disk 2.

```bash
"$eib" definition create rocky --stage1-image "$rocky-stage1" --stage2-image "$rocky-stage2"
"$eib" workflow deploy "$id" --disk 2 --definition rocky
"$eib" instance show "$id"
aws ssm start-session --target "$id"
```

Require fresh `starts` on disk2, in sync, Rocky 9 and root on DISK2. DISK1 must retain its UUID. The Ubuntu proof must be absent from Rocky's /var/tmp. If using shared data, verify the mount and original value with `cat /data/eib-proof`, then append with `echo rocky | sudo tee -a /data/eib-proof`.

For a release check, create a proof file on Rocky with `date -u | sudo tee /var/tmp/eib-rocky-proof` and record its value.
Exit the guest session and run the [repair and resume check](#repair-resume-and-inspect-the-ui) from disk 2 before rollback.

Exit any open guest session and boot the intact Ubuntu disk.

```bash
"$eib" workflow boot "$id" --disk 1
"$eib" instance show "$id"
aws ssm start-session --target "$id"
```

Repeat the Ubuntu checks. Require the original UUID and `cat /var/tmp/eib-ubuntu-proof` value without reinstalling. Shared data must retain both lines. Exit.

## Repair, resume and inspect the UI

Start with disk 1 running and no pending installs. When testing disk 2 before rollback, use disk 2 and Rocky for the same checks through resume.
Record the EBS IDs, labels and filesystem UUIDs of all attached OS volumes and the proof value on the running OS.

```bash
"$eib" workflow repair "$id"
"$eib" instance show "$id"
aws ssm start-session --target "$id"
```

Require hold and fresh `stays` on disk0. Verify the memory OS has a RAM root and no mounted OS volumes.
Run `lsblk -o NAME,SERIAL,LABEL,UUID,MOUNTPOINTS` and require unchanged IDs, labels and UUIDs on every OS volume.
Held status copies earlier image names and cannot prove the volumes are unchanged.
Exit. Confirm the underlying request still selects the original disk with no install or nextboot before clearing hold.

```bash
"$eib" workflow resume "$id"
"$eib" instance show "$id"
aws ssm start-session --target "$id"
```

Require hold gone and repeat the OS and proof checks. Exit. For disk 2, return to rollback here.

Run the experimental UI locally with the operator identity. Keep the unauthenticated server on loopback.

```bash
"$eib" ui --bucket "$bucket"
```

Open http://127.0.0.1:8484 and inspect the machine without submitting changes. Its page sends one read-only SSM command per boot to verify the install. In another local terminal compare the bucket, region, role, images, current disk and sync with the CLI.

```bash
curl -fsS http://127.0.0.1:8484/api/bucket
curl -fsS http://127.0.0.1:8484/api/instances
```

Stop the UI with Ctrl+C. Pass only if every required observation matches. Record skipped options separately.

## Clean up and report

1. Close sessions and stop all writers. Recheck account, region and recorded IDs. Terminate only the test instance. Wait for termination and remove any surviving test EBS volumes.
2. [Deregister only the new AMI](https://docs.aws.amazon.com/AWSEC2/latest/UserGuide/deregister-ami.html) and delete its recorded snapshot if still present. Check for leftover Packer instances, volumes, snapshots, security groups and key pairs, including after failed builds.
3. Remove dedicated test policies, instance profile, roles and any test networking. Never remove shared infrastructure.
4. Keep claims throughout operation. Only when retiring the entire isolated sandbox, have the administrator [empty the disposable bucket](https://docs.aws.amazon.com/AmazonS3/latest/userguide/empty-bucket.html) including all object versions and delete markers, abort incomplete uploads and delete the bucket. Verify no billable test resources remain.
5. On the workstation, remove the extracted CLI and its temporary directory. Remove the test checkout including `out/published/disk.raw` and local images downloaded only for the lab. Preserve any shared Docker cache.

Publish only a scrubbed summary. Omit credentials, IDs, bucket names, addresses, hostnames, raw logs and screenshots.

```text
UTC date, region, instance type, disk sizes
CLI and disk revision, Ubuntu and Rocky revisions
Each step     PASS / FAIL / SKIPPED     elapsed time
Expected and observed status, OS, root label, proof match
First failure and sanitized error
Cleanup verified or remaining resource types
```
