# Two OS disks in one machine: the design

Status: the owner approved the 13 states on 2026-12-26. The steps in [two-os-disks-scenarios.md](two-os-disks-scenarios.md) wait for the owner's approval.
Nothing of it is built yet.

One convention for every machine. A machine with one OS disk uses `disk1` only. With a second OS disk it can install the next OS
beside the one that runs, switch to it, and go back.

## 1. The bucket
```
definitions/<name>/definition.env     as before
scripts/<name>                        as before
instances/<instance id>/
├─ hold                 empty. Stay in the memory OS, do nothing. Wins over everything
├─ status               written by the machine, for people. Never an input of the machine
├─ boot/                at most one of these, empty
│  ├─ disk0             the memory OS. The same as no file
│  ├─ disk1             OS 1
│  └─ disk2             OS 2
├─ disk1/
│  ├─ definition.env    the keys as before, with DEFINITION=<name>
│  ├─ install           empty. Wipe and install disk 1
│  └─ nextboot          empty. When the installs are done, boot disk 1
└─ disk2/               the same for disk 2
```
- Each disk has its own lookup, with the rules as before: `instances/<id>/disk<N>/definition.env`, then the definition it names or else that of the
  group-id tag, then `default`. So a machine that takes everything from its tag needs no `definition.env` of its own.
- S3 has no folders. An empty `boot/` or `disk2/` does not exist, and no placeholder is needed.

## 2. The 13 valid states
An empty `boot/` is the same as `boot/disk0`. A file that a line does not name must not be there. Only `hold` allows any other file beside it.
```
 1  hold                                             stay in the memory OS
 2  boot/disk0                                       stay in the memory OS
 3  boot/disk1                                       boot OS 1
 4  boot/disk2                                       boot OS 2

    boot/disk0 + disk1/install
 5     no nextboot                                   install 1, stay in the memory OS
 6     disk1/nextboot                                install 1, boot OS 1
 7     disk2/nextboot                                install 1, boot OS 2

    boot/disk0 + disk2/install
 8     no nextboot                                   install 2, stay in the memory OS
 9     disk1/nextboot                                install 2, boot OS 1
10     disk2/nextboot                                install 2, boot OS 2

    boot/disk0 + disk1/install + disk2/install
11     no nextboot                                   install both, stay in the memory OS
12     disk1/nextboot                                install both, boot OS 1
13     disk2/nextboot                                install both, boot OS 2
```
Everything else is an error:
- E1 `boot/` has more than one file, or a file with another name.
- E2 `install` is there while `boot/` is `disk1` or `disk2`.
- E3 `nextboot` is there without any `install`, or on both disks.
- E4 `boot/` or `nextboot` names a disk that has no OS and no `install`. The status says which disks have an OS. Without a status the utility
  warns that it cannot tell, and the machine checks it before it wipes anything.
- E5 `install` is there, and the definition of that disk is broken, lacks an image, or names a script that does not exist.
- E6 disk 2 is used, and EC2 shows no volume at `/dev/sdc` or `/dev/xvdc`.
- E7 the folder of the instance has a file that is not in the convention. The machine ignores this one.

With `hold` the state is 1, and the utility still reports the errors.

Five models made this map on their own from the same rules, as all 480 combinations of the files and of where GRUB points. Three gave the same answer on
every row. One differs only in what it calls leftover files. One refused states 7 and 9, which the owner asked for.

## 3. Who does what
- The Go utility on the operator's computer changes S3, reads it again, checks it, and reboots the machine through EC2. Then its work is over.
- The machine does the rest. The memory OS removes `install` and `nextboot`, and changes `boot/` after an install. It uses the same Go program, inside the memory OS.
- So the role of the machine must allow it to write and delete `boot/*`, and to delete `disk*/install` and `disk*/nextboot`, in its own folder.
- Every way from a start to an end, step by step: [two-os-disks-scenarios.md](two-os-disks-scenarios.md).

S3 enforces nothing. The Go utility does, with one function that takes one machine and returns the state and the errors.
`check`, `instance show`, `instance list`, the API and every command that writes use that same function.
- Each command writes one complete state, and removes an `install` or `nextboot` that an earlier command left. When the result would match no state it writes nothing and exits 1.
- After the write it lists and reads the folder again, not from its cache. When that matches no state it says which file is wrong and what to run, does not reboot, and exits 1.
- `hold` always writes, and `hold --reboot` always reboots, because hold wins over every error.
- `definition set`, `script set` and `script delete` check the machines that use what they changed.
- The machine does not trust the bucket either: when nothing matches it installs nothing, ends in the memory OS, and the status says why.

## 4. Disks
| Disk | EBS name | Label | |
|---|---|---|---|
| 0 | /dev/xvda | BOOT_CTRL | GRUB, stage 0, a stage 1 for each OS disk |
| 1 | /dev/sdb | DISK1 | in the AMI already |
| 2 | /dev/sdc | DISK2 | the operator attaches it |
| 3 | any other name, such as /dev/sdf | PERSISTENT | data, on /data as before. Never installed on |

- Disk N is the disk with the label DISK N. If no disk has it: the blank disk with that EBS name (xvdb and xvdc count too). Never a disk with data and another label.
- Without a readable EBS name, as in QEMU, disk 1 may be the only blank disk, and disk 2 is found by its label only. So the way from a blank /dev/sdc is unit-tested, and proven only on EC2.
- The name inside Linux (`nvme1n1`) can differ. The README says so.

## 5. Disk 0 and GRUB
`/disk1/` and `/disk2/` on disk 0 each hold `stage1-vmlinuz`, `stage1-initrd.img` and `image`. `image` is the name of the installed OS. It is deleted before
the first write of an install and written last, so it is also the sign that the install of that disk is complete.
```
if   [ -e /grub-disk1 ]; then      /disk1/stage1-*   eib.disk=1
elif [ -e /grub-disk2 ]; then      /disk2/stage1-*   eib.disk=2
else                               the memory OS
fi
```
"Points GRUB at diskN" means: make the file `/grub-diskN` on disk 0 and remove the other one. "At disk0" means: remove both. Nothing rewrites `grub.cfg`.

GRUB cannot read S3. An OS never starts before stage 1 of its disk, which lives on disk 0, has read S3. So S3 and GRUB can differ only until the next reboot.
A stage 1 that does not load cannot be repaired from S3. That machine must be built again.

## 6. Stage 1
```
hold, no state matches, or boot/ is disk0 or empty     point GRUB at disk0, reboot
boot/ is the other disk                                point GRUB at that disk, reboot
boot/ is its own disk                                  start its OS, by switch root or kexec as before
its OS cannot start                                    write the reason into /note on disk 0, point GRUB at disk0, reboot
S3 cannot be read for 5 minutes                        point GRUB at disk0, reboot
```
It never installs and changes no request file in S3.

## 7. The memory OS
```
hold                          stay, touch no disk
S3 cannot be read             keep trying
/note is on disk 0            remove it, write the reason to status, stay once
no state matches              stay, write the reason to status
boot/ is disk1 or disk2       no complete OS there: stay and say so. Else point GRUB there, reboot
boot/ is disk0 or empty
├─ no install                 stay
└─ install                    check the definitions, the images and the disks, also the disk that nextboot names. A problem: wipe nothing, stay
   ├─ disk 1, then disk 2     install it, then remove its install. A failure: stop, leave install and nextboot, stay
   ├─ no nextboot             stay
   └─ nextboot                remove boot/disk0, write boot/diskN, remove nextboot, point GRUB at diskN, reboot
```
This order is on purpose. A machine that dies halfway may install a finished disk once more and never boots half an OS. At worst it waits in the memory OS with an error in the status.
`STAGE0_SCRIPTS` of a disk run in place of the built-in install of that disk, with its number in `EIB_DISK`.

## 8. The status
`instances/<id>/status`: the first line as in the report before (`<time> <commit> <word>`), then `BOOT=`, `DISK1=` and `DISK2=`, then the last lines of the log.
`BOOT` is the disk that stage 0 started last. `DISK1` and `DISK2` are the installed images, empty for none. With `hold` no disk is mounted, so these three
lines are taken over from the status before.
`instance show` and `instance list` compare `boot/` with `BOOT` and say `in sync` or `needs a reboot`.

## 9. What the Go program gives the boot scripts
This is the seam between the two. `self show` reads definitions only for a disk that has `install` or that `boot/` names, and never fails for a mistake in the bucket.
The machine reads the fixed keys, so it needs no right to list.
```
INSTANCE_ID=i-0abc123
HOLD=yes|no               with yes, the lines below may be empty
BOOT=disk0|disk1|disk2    disk0 when there is no file
PROBLEM=                  no state matches: which file is wrong. Else empty
NEXTBOOT=disk1|disk2      empty when there is none
DISK1_INSTALL=yes|no
DISK1_BROKEN=             the lookup of this disk fails: neither install nor boot it
DISK1_NO_IMAGE=           an image is missing: do not install it
DISK1_STAGE0_SCRIPTS=     DISK1_STAGE2_SCRIPTS=  DISK1_STAGE1_IMAGE=  DISK1_STAGE2_IMAGE=  DISK1_TRANSITION=
DISK2_...                 the same
```
`self status runs|stays|left [BOOT DISK1 DISK2]` writes the status. The three arguments are the values of the lines with these names, and can be empty. Without them the lines of the status before stay.
`self report` is gone. `self get`, `self delete`, `lookup` and `export` stay as they are.

## 10. CLI
```
instance install ID... --disk 1|2|1,2 [--boot 1|2] [--reboot] [--yes]     without --boot it stays in the memory OS after the install
instance boot ID... --disk 0|1|2 [--reboot] [--yes]                       also cancels an install that is still waiting
instance hold, clear-hold, reboot, show, list, forget                     as before
instance set ID... [--disk 1|2] KEYS                                      --disk is 1 when it is left out
```
- An install on the disk that runs warns that this OS is wiped and needs `--yes`.
- `instance local`, `clear-local` and `clear-install` are gone.

## 11. Workflows
`workflow` is a group of commands in the same Go utility, for what people do most. Each one is a state of section 2, a reboot, and then a wait until it is done.
The `instance` commands stay for everything else. A workflow takes one machine.
```
most common
  workflow setup ID [--definition NAME]              install every OS disk that is attached, boot disk 1
  workflow boot ID --disk 0|1|2                      boot that disk, install nothing
  workflow deploy ID --disk 1|2 [--definition NAME]  install that disk, boot it
less common
  workflow repair ID                                 write hold: stay in the memory OS
  workflow resume ID                                 remove hold, do what the other files in S3 say
help
  workflow ID                                        what runs now, what is on each disk, and the commands that make sense now
  workflow watch ID                                  follow a machine that is on its way. --once looks one time and exits 0 done, 1 failed, 3 not yet
```
Rules:
- `--definition NAME` writes `DEFINITION=NAME` into `disk<N>/definition.env` of each disk it installs, before `install`. Without it the lookup of section 1 decides.
- `setup`, `boot` and `deploy` write one complete state. They remove `hold` and any `install` or `nextboot` that was there. `hold` goes last.
- `boot --disk N` is refused when disk N has no OS. `deploy --disk N` is refused when disk N is not attached.
- `--yes` is needed when a workflow wipes the OS that runs, when `setup` wipes a disk that has an OS, and when `resume` starts an install that waits.
- `repair` always works. It leaves the other files as they are.
- `resume` is refused when there is no `hold`, or when the other files match no state.
- The credentials and the region come from the environment, as for every command.

What a workflow does:
```
1. check: the result must be one of the 13 states, and the rules above
2. write S3, read it again, check it again
3. reboot the machine through EC2, once. Every later reboot is the machine's own
4. wait until the status says that the memory OS runs                   only with an install, a boot of disk 0, or a repair
5. wait until install is gone from S3                                   only with an install
6. wait until boot/ says the disk and nextboot is gone                  only with an install
7. wait until the machine is online in SSM after the last reboot
8. ask the machine through SSM: which disk is the root, which image is installed there, where does GRUB point
9. done, or what failed and the command to run next
```
- The machine finishes without the utility. When the utility stops or loses its connection, `workflow watch` goes on from what S3 and the machine say. It keeps no file of its own.
- `--no-wait` ends after 3. A step function can call that, and then `workflow watch --once` in a loop.
- It needs the rights `ec2:RebootInstances`, `ssm:DescribeInstanceInformation`, and new: `ssm:SendCommand` and `ssm:GetCommandInvocation`.

GRUB: stage 1 of disk 1 and stage 1 of disk 2 are both stored on disk 0, not on the OS disk, and both can point GRUB at disk0. Without that a broken OS could never get back to the memory OS.
It is a required test of every stage 1 image: with `hold` in S3 the machine must end in the memory OS.

## 12. Data and down time
Both OS share `/data`. Going back does not undo what the other OS changed there. Take a snapshot first when an upgrade changes a database.
The machine is down while it installs. Measured on a t3.small with one OS disk: 67 to 79 seconds from a running OS to SSM. A switch without an install is about 50 seconds, an estimate.

## 13. Order of the work
1. ec2-memory-os: `grub.cfg` with the two disks, its test and README.
2. This repository: the lookup, the function of section 3, `check`, `self show`, and unit tests: all 160 combinations of the files, with the 13 states of section 2 as the only valid ones. E4 to E7 have their own tests.
3. Stage 0 and stage 1: disks, `boot/`, `nextboot`, the status. QEMU tests with the life cycle: install 1, install 2 beside it, switch, go back, both at once, a failed install, an OS that cannot start.
4. The CLI, then the workflows, and the README.
5. The API and the UI.
6. New stage 1 images of Ubuntu and Rocky, whose README and tests use the new label.
ec2-memory-os and this repository go together: this repository builds from the published images of ec2-memory-os, and the new `grub.cfg` does not work with the old stage 0. So the images of
ec2-memory-os are built locally for the tests, and the two are merged one after the other when everything passes. Then the Ubuntu and Rocky images.
Later, only when the owner says so: a new AMI and one run on EC2.
