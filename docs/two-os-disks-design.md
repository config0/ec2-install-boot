# Two OS disks in one machine: the design

Status: designed, nothing of it is built yet. The 13 states, the steps in [two-os-disks-scenarios.md](two-os-disks-scenarios.md) and the workflows were written down with the owner on 2026-12-26.
The work is on the branch `blue-green`, here and in ec2-memory-os.

One convention for every machine. A machine with one OS disk uses `disk1` only. With a second OS disk it can install the next OS
beside the one that runs, switch to it, and go back.

## 1. The bucket
```
definitions/<name>/definition.env     as before
scripts/<name>                        as before
instances/<instance id>/
├─ hold                 empty. Stay in the memory OS, do nothing. Wins over everything
├─ status               written by the machine, for people and for the Go utility. The machine never decides by it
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
An empty `boot/` is the same as `boot/disk0`. A file that a line does not name must not be there. Only `hold` allows any other file beside it. The settings (`definition.env`) and `status` may always be there.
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
- E7 the folder of the instance has any other file that is not in the convention. This one is a warning: it stops nothing, and the machine ignores it.

With `hold` the state is 1, and the utility still reports the errors.

## 3. Who does what
- The Go utility on the operator's computer changes S3, reads it again, checks it, and reboots the machine through EC2. An `instance` command ends there. A `workflow` then
  follows the machine until it is done.
- The machine does the rest. The memory OS removes `install` and `nextboot`, and changes `boot/` after an install. It uses the same Go program, inside the memory OS.
- So the role of the machine must allow it to write `status`, to write and delete `boot/*`, to delete `disk*/install` and `disk*/nextboot` in its own folder, and to list the bucket:
  without that right S3 answers "access denied" for a file that is not there.
- Every way from a start to an end, step by step: [two-os-disks-scenarios.md](two-os-disks-scenarios.md).

S3 enforces nothing. The Go utility does, with one function that takes one machine and returns the state and the errors.
`check`, `instance show`, `instance list`, the API and every command that writes use that same function.
- A command that boots or installs writes one complete state, whatever was there before. It removes the `hold`, `install` and `nextboot` that it does not want. When the result would match no state it writes nothing and exits 1.
- It writes in this order: settings, `boot/`, `nextboot`, `install`, and last it removes `hold`. It writes its file in `boot/` again also when that file is there: the time that S3
  gives it is the time of the request, and only a status newer than that is an answer. `resume` writes that file again too, and `repair` writes `hold` again.
- After the write it lists and reads the folder again, not from its cache. When that matches no state it says which file is wrong and what to run, does not reboot, and exits 1.
- `hold` always writes, and `hold --reboot` always reboots, because hold wins over every error.
- `definition set`, `script set` and `script delete` check the machines that use what they changed.
- The machine does not trust the bucket either: when nothing matches it installs nothing, ends in the memory OS, and the status says why. It lists `boot/`, so it sees a wrong name there.

## 4. Disks
| Disk | EBS name | Label | |
|---|---|---|---|
| 0 | /dev/xvda | BOOT_CTRL | GRUB, stage 0, a stage 1 for each OS disk |
| 1 | /dev/sdb | DISK1 | in the AMI already |
| 2 | /dev/sdc | DISK2 | not in the AMI. The operator attaches it, no reboot is needed |
| 3 | any other name, such as /dev/sdf | PERSISTENT | data, on /data as before. Never installed on |

- Disk N is the disk with the label of its number, `DISK1` or `DISK2`. If no disk has it: the blank disk with that EBS name (xvdb and xvdc count too). Never a disk with data and another label.
- `DISK1` and `DISK2` take the place of `TARGET_ROOT` everywhere: the format, fstab, switch root and the kexec command line.
- Without a readable EBS name, as in QEMU, disk 1 may be the only blank disk, and disk 2 is found by its label only. So the way from a blank /dev/sdc is unit-tested, and proven only on EC2.
- The name inside Linux (`nvme1n1`) can differ. The README says so.

## 5. Disk 0 and GRUB
`/disk1/` and `/disk2/` on disk 0 each hold `stage1-vmlinuz`, `stage1-initrd.img`, `transition` (switch root or kexec) and `image`. `image` is the name of the installed OS. It is deleted before
the first write of an install and written last, so it is also the sign that the install of that disk is complete.
```
if   [ -e /grub-disk1 ]; then      /disk1/stage1-*   eib.disk=1
elif [ -e /grub-disk2 ]; then      /disk2/stage1-*   eib.disk=2
else                               the memory OS
fi
```
Nobody points GRUB at a disk before it has seen that `/diskN/image` and the two stage 1 files are there.
"Points GRUB at diskN" means: make the file `/grub-diskN` on disk 0 and remove the other one. "At disk0" means: remove both. Nothing rewrites `grub.cfg`.

GRUB cannot read S3. An OS never starts before stage 1 of its disk, which lives on disk 0, has read S3. So S3 and GRUB can differ only until the next reboot, or while the memory OS stays because of `hold` or an error.
A stage 1 that does not load cannot be repaired from S3. That machine must be built again.

## 6. Stage 1
```
hold, no state matches, or boot/ is disk0 or empty     point GRUB at disk0, reboot
boot/ is the other disk                                point GRUB at that disk, reboot. No complete OS there: point GRUB at disk0, reboot
boot/ is its own disk                                  write the status "starts", start its OS, by switch root or kexec as in /diskN/transition
its OS cannot start                                    write the reason into /note on disk 0, point GRUB at disk0, reboot
S3 cannot be read for 5 minutes                        point GRUB at disk0, reboot
```
It never installs and changes no request file in S3. It reads no definition, so a mistake in a definition never stops a boot.

## 7. The memory OS
```
hold                          stay, touch no disk
S3 cannot be read             keep trying
/note is on disk 0            remove it, write the reason to status, stay once
no state matches              stay, write the reason to status
boot/ is disk1 or disk2       no complete OS there: stay and say so. Else point GRUB there, reboot
boot/ is disk0 or empty
├─ no install                 stay
└─ install                    check the definitions, the images and the disks, and that the disk of nextboot has an OS or gets one. A problem: wipe nothing, stay
   ├─ disk 1, then disk 2     install it, then remove its install. A failure: stop, leave install and nextboot, stay
   ├─ no nextboot             stay
   └─ nextboot                remove it together with the last install, remove boot/disk0, write boot/diskN, point GRUB at diskN, reboot
```
With a `nextboot` the order of the last changes is: remove `nextboot`, remove the last `install`, remove `boot/disk0`, write `boot/diskN`. So S3 matches a valid state at every
moment, and nobody who looks sees an error. A machine that dies halfway may install a disk once more, or waits in the memory OS. It never boots half an OS.

`STAGE0_SCRIPTS` of a disk run in place of the built-in install of that disk, with its number in `EIB_DISK`. `boot.sh --built-in` then installs that one disk. Removing `install`, the next
disk and the reboot stay with the memory OS. When the scripts end and `/diskN/image` is not there, that is a failed install.

## 8. The status
`instances/<id>/status`: the first line `<time> <commit> <word>`, then `BOOT=`, `DISK1=` and `DISK2=`, then the last lines of the log.
```
runs      the memory OS is at work                       BOOT=disk0
stays     the memory OS rests. The log says why          BOOT=disk0
starts    stage 1 of disk N starts its OS                BOOT=diskN
```
`DISK1` and `DISK2` are the installed images, empty for none. With `hold` no disk is mounted, so these two are taken over from the status before.
The newest status says what runs: the memory OS, or OS N. That is how the utility knows which OS an install would wipe.
`instance show` and `instance list` say `needs a reboot` when S3 asks for something else than what runs, or when `hold`, `install` or `boot/` is newer than the status. Else `in sync`.

## 9. What the Go program gives the boot scripts
This is the seam between the two. `self show` reads definitions only for a disk that has `install`, and never fails for a mistake in the bucket.
```
INSTANCE_ID=i-0abc123
HOLD=yes|no               with yes, the lines below may be empty
BOOT=disk0|disk1|disk2    disk0 when there is no file
PROBLEM=                  no state matches: which file is wrong. Else empty
NEXTBOOT=disk1|disk2      empty when there is none
DISK1_INSTALL=yes|no
DISK1_BROKEN=             why this disk cannot be installed: the lookup fails or an image is missing
DISK1_STAGE0_SCRIPTS=     DISK1_STAGE2_SCRIPTS=  DISK1_STAGE1_IMAGE=  DISK1_STAGE2_IMAGE=  DISK1_TRANSITION=
DISK2_...                 the same
```
`self status runs|stays|starts [BOOT DISK1 DISK2]` writes the status. The stage 1 build has it too.
`self boot disk1|disk2` removes the other files of `boot/` and writes this one.
`self report` is gone. `self get`, `self delete`, `lookup` and `export` stay as they are.

## 10. CLI
```
instance install ID... --disk 1|2|1,2 [--boot 1|2] [--reboot] [--yes]     without --boot it stays in the memory OS after the install
instance boot ID... --disk 0|1|2 [--reboot] [--yes]                       also cancels an install that is still waiting
instance hold, clear-hold, reboot, show, list, forget                     as before, but for the lines below
instance set ID... [--disk 1|2] KEYS                                      --disk is 1 when it is left out
```
- `--yes` is needed to wipe the OS that runs, to reboot a machine with an `install` that waits (`reboot`, `clear-hold`), and for an install without `--boot` while an OS runs, because the machine does not come back to an OS by itself.
- `hold --reboot` never asks.
- `forget` is refused for a machine that is not terminated: without its folder it would stay in the memory OS at the next reboot.
- `instance local`, `clear-local` and `clear-install` are gone.

## 11. Workflows
`workflow` is a group of commands in the same Go utility, for what people do most. Each one is a state of section 2, a reboot, and then a wait until it is done.
The `instance` commands stay for everything else. A workflow takes one machine.
```
most common
  workflow setup ID [--definition NAME] [--yes]        install every OS disk that is attached, boot disk 1
  workflow boot ID --disk 0|1|2                        boot that disk, install nothing
  workflow deploy ID [--disk 1|2] [--definition NAME] [--boot 1|2] [--yes]
                                                       install that disk, boot it. Without --disk: the disk that does not run.
                                                       --boot: boot the other one after the install
less common
  workflow repair ID                                   write hold: stay in the memory OS
  workflow resume ID [--yes]                           remove hold if it is there, do what the other files in S3 say. Also the next try after a failed install
help
  workflow ID                                          what runs now, what is on each disk, and the commands that make sense now
  workflow watch ID [--once]                           follow a machine that is on its way
each has --no-wait: end after the reboot
```
Rules:
- `--definition NAME` makes `disk<N>/definition.env` of each disk it installs say `DEFINITION=NAME` and nothing else. It prints the keys that go. Without it the lookup of section 1 decides.
- For two versions on a new machine: `instance set --disk 1` and `instance set --disk 2` first, then `setup` without `--definition`.
- Before the write each one prints what it will do: the image for each disk, where that name comes from, and the OS that is lost.
- `setup`, `boot` and `deploy` work from every start, also when S3 matches no state.
- `boot --disk N` is refused when disk N has no OS. It prints the `deploy` command.
- `deploy --disk 2` is refused when disk 2 is not attached. It prints the `aws ec2 create-volume` and `attach-volume` commands, with `/dev/sdc`. `setup` installs disk 1 alone then, and says so.
- `deploy` without `--disk` is refused while the memory OS runs. It prints both commands.
- `--yes` is needed when a workflow wipes the OS that runs, when `setup` wipes a disk that has an OS, when `resume` starts an install that waits, and to break off an install that is running (`boot --disk 0` and `repair` never ask).
- `repair` is never refused. It leaves the other files as they are.
- `resume` is refused when the other files match no state, when they boot a disk without an OS, or use a disk 2 that is not attached.
- A machine that does not run is refused. It prints the `aws ec2 start-instances` command.
- The credentials and the region come from the environment, as for every command.

What a workflow does:
```
1. check the result and the rules above, print the plan
2. write S3, read it again, check it again
3. reboot the machine through EC2, once. Every later reboot is the machine's own
4. look every few seconds at S3, and print each new thing: the memory OS runs, OS N is installed, install is gone, boot/ says disk N
5. done, when a status that is newer than the request says that the goal runs, and SSM has heard from the machine after that status
     the goal is an OS: "starts" with BOOT=diskN. This also proves that GRUB points at disk N, because only stage 1 of disk N writes it
     the goal is the memory OS: "stays"
6. failed, when a newer "stays" comes and the goal is something else, when nothing is heard for 10 minutes, or when one install takes longer than 15 minutes
     it prints the reason from the status and the command to run next
```
- `watch --once` looks one time and exits with 0 done, 1 failed, 2 could not look, for example no credentials, 3 not yet.
- The machine finishes without the utility. When the utility stops or loses its connection, `workflow watch` goes on from what S3 says. It keeps no file of its own.
- A step function can call a workflow with `--no-wait`, and then `workflow watch --once` in a loop.
- It needs no new right: `ec2:RebootInstances` and `ssm:DescribeInstanceInformation`, as before. It runs no command on the machine.
- After `repair` it prints how to log in through SSM and how to mount the disk, and the three commands that can come next.

GRUB: stage 1 of disk 1 and stage 1 of disk 2 are both stored on disk 0, not on the OS disk, and both can point GRUB at disk0. Without that a broken OS could never get back to the memory OS.
It is a required test of every stage 1 image: with `hold` in S3 the machine must end in the memory OS.

## 12. Data and down time
Both OS share `/data`. Going back does not undo what the other OS changed there. Take a snapshot first when an upgrade changes a database.
The machine is down while it installs. Measured on a t3.small with one OS disk: 67 to 79 seconds from a running OS to SSM. A switch without an install is about 50 seconds, an estimate.

## 13. What this does not solve
- A stage 1 that does not load, or hangs before it reads S3. GRUB has no fallback. The machine must be built again.
- An OS that starts and then hangs. Nobody on the machine sees it. `workflow repair` brings the machine back to the memory OS.
- An OS disk whose volume somebody replaces. Disk 0 and the status still name the old OS. `workflow deploy` to that disk repairs it.
- Two people who change the same machine at the same moment. There is no lock.
- One workflow for many machines. A workflow takes one machine. The `instance` commands take many.

## 14. Order of the work
1. ec2-memory-os: `grub.cfg` with the two disks, its test and README.
2. This repository: the lookup, the function of section 3, `check`, `self show`, and unit tests: all 160 combinations of the files, with the 13 states of section 2 as the only valid ones. E4 to E7 have their own tests.
3. Stage 0 and stage 1: disks, `boot/`, `nextboot`, the status. QEMU tests with the life cycle: install 1, install 2 beside it, switch, go back, both at once, a failed install, an OS that cannot start.
4. The CLI, then the workflows, and the README.
5. The API and the UI.
6. New stage 1 images of Ubuntu and Rocky, whose README and tests use the new label.
ec2-memory-os and this repository go together: this repository builds from the published images of ec2-memory-os, and the new `grub.cfg` does not work with the old stage 0. So the images of
ec2-memory-os are built locally for the tests, and the two are merged one after the other when everything passes. Then the Ubuntu and Rocky images.
Later, only when the owner says so: a new AMI and one run on EC2.
