# Two OS disks in one machine: the design

The Go utility, boot scripts, API and UI support one or two OS disks.
See [Deploy and roll back](../README.md#deploy-and-roll-back) for the operator commands
and [two-os-disks-scenarios.md](two-os-disks-scenarios.md) for the steps in each case.

## The goal
Manage EC2 machines from one place, by files in S3 and one Go utility. Nobody needs the serial console.
- One machine holds two installed operating systems. Install one beside the other, switch, and go back.
- An OS is never repaired in place by this tool. It is wiped and installed again from an OCI image.
- Whatever happens to an installed OS, the machine can always be sent back to the memory OS, where SSM works.

## The parts
```
GO UTILITY      ec2-install-boot. On the operator's computer it writes S3 and reboots machines. The same program is inside the memory OS, and a small build of it inside stage 1
DISK 0          the small disk of the AMI: GRUB, the memory OS, and one stage 1 for each OS disk. Never holds an installed OS
MEMORY OS       stage 0. A whole Ubuntu that runs from RAM, with SSM. The only one that installs
STAGE 1         a small system in RAM, made from the image of the OS it starts, with the kernel of that OS. Reads S3 at every boot, then starts the OS or goes back
OS 1, OS 2      stage 2. The installed operating systems, on disk 1 and disk 2
```
The normal boot, every time:
```
GRUB on disk 0 -> stage 1 of disk N, in RAM -> reads S3 -> switch root -> OS N on disk N
```
And with `hold`, or when something is wrong:
```
GRUB on disk 0 -> stage 1 of disk N -> reads S3 -> points GRUB at the memory OS, reboots -> memory OS, with SSM
```

## Where the disk selection lives
The operator chooses the disk in the UI or with `--disk`. The Go utility writes the disk number
in the S3 path. A definition describes an image pair and settings and can be used on either OS disk.

- ec2-memory-os, the base of the memory OS and of disk 0 with GRUB: `grub/grub.cfg`, `pack.sh`, `test/`, README.
- ec2-install-boot, the Go program, the boot scripts and the QEMU test: nearly everything, see below.
- ec2-boot-image-ubuntu and ec2-boot-image-rocky, sample OS images and the stage 1 made from them: built again at the end, README and tests with the new labels.

In this repository:
- `convention.go`, `definitions.go`: the files in S3 and the lookup of the settings. `check.go`: becomes the function of section 3. `machine.go`, `report.go`: `self ...`. `commands.go`, `instances.go`: the CLI. `ui*.go`, `ui/`: the API and the UI.
- `rootfs/`: `boot.sh`, shared by the memory OS and stage 1. `stage0/rootfs/`: what the memory OS does. `stage1/`: what stage 1 does, `slim.sh` makes it small.
- `test/boot.sh`: the QEMU cases, against the fake AWS in `test/fake`.

## Rules for whoever builds this
- Everything runs through `task`, see `task --list`. `task unit` runs the Go tests. `CASES="1 2a" task qemu` runs only cases 1 and 2a against a fake AWS. No bare `go` or `docker build`.
- No call to a real AWS account, no new AMI, and no real EC2 machine without the owner. No image is pushed from a computer: the GitHub Action publishes them.
- Build what is written here. When it does not work as written, stop and ask the owner. Do not change the design on the way.
- GRUB gets no fallback and no counting of failed boots. That was decided.
- Section 14 has the order. Each step ends with its tests green.

## 1. The bucket
```
definitions/<name>/definition.env     as before
scripts/<name>                        as before
instances/<instance id>/
├─ hold                 empty. Stay in the memory OS, do nothing. Wins over everything
├─ status               written by the machine, for people and for the Go utility. The machine never decides by it
├─ boot/                at most one marker
│  ├─ disk0             the memory OS. The same as no file
│  ├─ disk1             OS 1
│  └─ disk2             OS 2
├─ disk1/
│  ├─ definition.env    the keys as before, with DEFINITION=<name>
│  ├─ install           JSON with a new UUID and the two images with their digests. Wipe and install disk 1
│  ├─ nextboot          empty. When the installs are done, boot disk 1
│  └─ installed.json    written by the memory OS when an install is complete: the body of that install
└─ disk2/               the same for disk 2
```
- Write a fresh unique ID in the body of `boot/disk0` every time, even for a repeat or cancellation.
The Go utility generates random text. Other tools can use a new UUID for each request.
Leave `boot/disk1`, `boot/disk2` and `nextboot` empty. An empty `install` is a mistake, and nothing is installed.
- `installed.json` is a record and no request. It changes none of the 13 states. The boot stages read only whether it is there, for the first boot of a new owner.
- Each disk has its own lookup, with the rules as before: `instances/<id>/disk<N>/definition.env`, then the definition it names or else that of the
  group-id tag, then `default`. So a machine that takes everything from its tag needs no `definition.env` of its own.
- `KERNEL_OPTIONS` is a new key of a definition, for one line of extra kernel options, such as `isolcpus=2-7 nohz_full=2-7`. Section 5 says how it reaches the kernel.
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

### A machine with one OS disk
This is the ordinary machine: disk 0 to boot, disk 1 for the OS, and a data disk if it needs one. Nothing is switched on or off for it. It uses `disk1/` only, and 5 of the 13 states are left:
```
 1  hold                                             stay in the memory OS
 2  boot/disk0                                       stay in the memory OS
 3  boot/disk1                                       boot OS 1
 5  boot/disk0 + disk1/install                       install 1, stay in the memory OS
 6  boot/disk0 + disk1/install + disk1/nextboot      install 1, boot OS 1
```
What an operator runs:
```
a new machine       workflow setup ID --definition web-v41
a new version       workflow deploy ID --definition web-v42 --yes      wipes the OS that runs, so it needs --yes
go back             workflow deploy ID --definition web-v41 --yes      installs the old version again
a broken OS         workflow repair ID, then workflow deploy ID --definition web-v41
restart             workflow boot ID --disk 1
```
- The machine is down while it installs, also when it goes back. With two OS disks the old OS is still there, and going back is one switch.
- Everything that needs disk 2 is refused (E4, E6) before anything is written.
- A second OS disk can be attached later as `/dev/sdc`, with no change to the first.
- Disk 0 cannot be left out. The memory OS lives there, and it must stay when the OS disk is wiped.

Checked against the map of all combinations: from every start with one OS disk, each workflow is refused or ends in one of these 5 states, and none needs disk 2.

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
- The Go utility writes settings, `boot/`, `nextboot`, then `install`, and removes `hold` last.
  It rewrites the chosen boot marker even when the target is unchanged. The request time is the S3 LastModified
  of the boot marker. Only a newer status answers the request. `resume` rewrites the boot marker and `repair` rewrites `hold`.
- Several keys change in one command and S3 does not make that atomic. A partial request can appear between writes. Formatting that has already started on an OS volume is not reversed.
- After the write it lists and reads the folder again, not from its cache. When that matches no state it says which file is wrong and what to run, does not reboot, and exits 1.
- `hold` always writes, and `hold --reboot` always reboots, because hold wins over every error.
- `definition set`, `script set` and `script delete` check the machines that use what they changed.
- The machine does not trust the bucket either: when nothing matches it installs nothing, ends in the memory OS, and the status says why. It lists `boot/`, so it sees a wrong name there.

## 4. Disks
```
disk 0    /dev/xvda                        label BOOT_CTRL     GRUB, the memory OS, a stage 1 for each OS disk
disk 1    /dev/sdb                         label DISK1         in the AMI already
disk 2    /dev/sdc                         label DISK2         not in the AMI. The operator attaches it, no reboot is needed
data      any other name, as /dev/sdf      label PERSISTENT    on /data as before. Never installed on
```
- Disk N is the disk with the label of its number, `DISK1` or `DISK2`. If no disk has it: the blank disk with that EBS name (xvdb and xvdc count too). Never a disk with data and another label.
- The memory OS formats the selected disk with its own label. The same label identifies the root in fstab, switch root and the kexec command line. Two disks with the same requested label are ambiguous and the installer stops.
- Without a readable EBS name, as in QEMU, disk 1 may be the only blank disk, and disk 2 is found by its label only. So the way from a blank /dev/sdc is unit-tested, and proven only on EC2.
- The name inside Linux (`nvme1n1`) can differ. The README says so.

## 5. Disk 0 and GRUB
`/disk1/` and `/disk2/` on disk 0 each hold `stage1-vmlinuz`, `stage1-initrd.img`, `transition` (switch root or kexec), `options.cfg` (the kernel options) and `image`. `image` is the name of the
installed OS. It is deleted before the first write of an install and written last, so it is also the sign that the install of that disk is complete.
```
common="console=ttyS0 kho=off selinux=0 systemd.journald.forward_to_console=1 systemd.tty.term.console=dumb"
if   [ -e /grub-disk1 ]; then      source /disk1/options.cfg
                                   linux /disk1/stage1-vmlinuz $common rd.systemd.unit=multi-user.target eib.disk=1 $kernel_options
                                   initrd /disk1/stage1-initrd.img
elif [ -e /grub-disk2 ]; then      the same with disk2 and eib.disk=2
else                               linux /stage0-vmlinuz $common
                                   initrd /stage0-initrd.img
fi
```
- `systemd.tty.term.console=dumb` is new, for the memory OS and both stage 1: section 15, risk 1. It also goes into the kexec command line.
- `rd.systemd.unit` is new: section 6. systemd reads it only while it runs as an initramfs, so the OS on the disk does not see it.

Nobody points GRUB at a disk before it has seen that `/diskN/image` and the two stage 1 files are there.
"Points GRUB at diskN" means: make the file `/grub-diskN` on disk 0 and remove the other one. "At disk0" means: remove both. Nothing rewrites `grub.cfg`.

GRUB cannot read S3. An OS never starts before stage 1 of its disk, which lives on disk 0, has read S3. So S3 and GRUB can differ only until the next reboot, or while the memory OS stays because of `hold` or an error.
A stage 1 that does not load cannot be repaired from S3. That machine must be built again.

### Kernel options
After a switch root the OS runs on the kernel that GRUB on disk 0 started. So kernel options that somebody sets in the GRUB of the installed OS do nothing, and nothing warns about it. They are set in S3:
```
KERNEL_OPTIONS=isolcpus=2-7 nohz_full=2-7        in the definition of the disk, looked up as every other key, no quotes
/disk1/options.cfg on disk 0                      set kernel_options="isolcpus=2-7 nohz_full=2-7"
```
- The memory OS writes `options.cfg` when it installs the disk, and again each time it points GRUB at that disk. When it cannot read the definition then, it keeps the file and says so in the log: a mistake in a definition never stops a boot.
- So a change needs no install: `instance set ID --disk N --kernel-options "..."`, then `workflow boot ID --disk 0`, then `workflow boot ID --disk N`. A switch from OS 1 to OS 2 without the memory OS uses the file that is there.
- The Go utility refuses a value with `"`, `$`, `\` or a line break, which GRUB would read as its own language. It does not judge the options.
- With `TRANSITION=kexec` the same options are added to the kexec command line.
- A wrong option can stop stage 1 itself, for example huge pages that leave no memory for it. S3 cannot repair that, see the line above. Try new options on a machine that can be thrown away. Huge pages can also be set by the running OS.

## 6. Stage 1
```
hold, no state matches, or boot/ is disk0 or empty     point GRUB at disk0, reboot
boot/ is the other disk                                point GRUB at that disk, reboot. No complete OS there: point GRUB at disk0, reboot
boot/ is its own disk                                  write the status "starts", start its OS, by switch root or kexec as in /diskN/transition
its OS cannot start                                    write the reason into /note on disk 0, point GRUB at disk0, reboot
S3 cannot be read for 5 minutes                        point GRUB at disk0, reboot
```
It never installs and changes no request file in S3. It reads no definition, so a mistake in a definition never stops a boot.

### Stage 1 boots as an initramfs
`slim.sh` copies `/etc/os-release` to `/etc/initrd-release` in each stage 1 image.
GRUB passes `rd.systemd.unit=multi-user.target` so systemd starts `ec2-install-boot.service`.

### A refused switch must go back to the memory OS
Stage 1 keeps its EXIT trap until systemd accepts switch root or kexec. A refusal triggers recovery in the memory OS.
```
systemctl --no-block isolate ec2-install-boot-switch-root.target || die "systemd refused the switch root"
trap - EXIT
```
A QEMU case proves it, with a target that is not there.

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
### The identity of an install
The Go utility writes the identity into `install`. The memory OS installs exactly those digests and carries the same JSON along:
```
delete diskN/installed.json      before the first change of the disk. When that fails: wipe nothing, stay
stage 1 files and stage 2        by digest, not by tag
/etc/ec2-install-boot.json       in the new OS
/diskN/image on disk 0           the disk is complete
write diskN/installed.json       again and again while S3 cannot be reached
remove the request               as below
```
So `installed.json` is there only for a complete disk. A machine that stops in between has the request and no record, and installs again.
A request that somebody replaces during the install has another UUID. The memory OS then leaves the new request alone.

With a `nextboot` the order of the last changes is: remove `nextboot`, remove the last `install`, remove `boot/disk0`, write `boot/diskN`. So S3 matches a valid state at every
moment, and nobody who looks sees an error. A machine that dies halfway may install a disk once more, or waits in the memory OS. It never boots half an OS.

The memory OS checks for cancellation between install steps and again when the first stage 2 bytes arrive, just before formatting.

When an install ends with `nextboot`, the guarded `self boot` deletes `boot/disk0` only if its S3 ETag still matches the `REQUEST_AT` token saved at the start of that step. A new unique `boot/disk0` body in the same clock second still wins.

On a dual install it advances the `runs` phase clock for disk 2 and uploads status before it deletes the disk 1 `install` marker. If the upload for disk 2 fails, the memory OS retries once, then stops and leaves the request markers. Other status writes are best effort.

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
When status says `runs` but `boot/` names an installed OS, the utility cannot tell which disk runs. It requires confirmation before a wipe. With two volumes, name the target explicitly.

Stage 1 tries to publish `runs` with `BOOT=disk0` before it reboots into the memory OS on failure. If every status write fails, a fresh SSM ping alone cannot tell recovery from a running OS.

## 9. What the Go program gives the boot scripts
This is the seam between the two. `self show` reads definitions only for a disk that has `install`, and in the memory OS also
for the disk that it boots next, for its kernel options. It never fails for a mistake in the bucket.
```
INSTANCE_ID=i-0abc123
HOLD=yes|no               with yes, the lines below may be empty
BOOT=disk0|disk1|disk2    disk0 when there is no file
PROBLEM=                  no state matches: which file is wrong. Else empty
NEXTBOOT=disk1|disk2      empty when there is none
DISK1_INSTALL=yes|no
DISK1_INSTALL_ID=         the UUID in the body of disk1/install
DISK1_STAGE1_PULL=        DISK1_STAGE2_PULL=     the two images by digest. The memory OS installs these
DISK1_BROKEN=             why this disk cannot be installed: the lookup fails or an image is missing
DISK1_STAGE0_SCRIPTS=     DISK1_STAGE2_SCRIPTS=  DISK1_STAGE1_IMAGE=  DISK1_STAGE2_IMAGE=  DISK1_TRANSITION=
DISK1_KERNEL_OPTIONS=
DISK2_...                 the same
REQUEST_AT=               opaque token for boot/disk0, or absent when there is no boot/disk0
```
`REQUEST_AT` combines the S3 LastModified time and ETag of `boot/disk0`. The boot scripts compare the whole value.
For an install, the Go utility lists the request again after reading definitions. A changed request clears the install
settings and sets `PROBLEM`, or honours `hold`.

`self status runs|stays|starts [BOOT DISK1 DISK2]` writes the status. The stage 1 build has it too.
`self boot disk1|disk2` removes the other files of `boot/` and writes this one.
`self installation diskN ID` writes the identity of the waiting install to stdout, and fails when the request has another UUID.
`self installed diskN FILE` writes that file as `diskN/installed.json`.
`self report` is gone. `self get`, `self delete`, `lookup` and `export` stay as they are.

## 10. CLI
```
instance install ID... --disk 1|2|1,2 [--boot 1|2] [--reboot] [--yes]     without --boot it stays in the memory OS after the install
instance boot ID... --disk 0|1|2 [--reboot] [--yes]                       also cancels an install that is still waiting
instance hold, clear-hold, reboot, show, list, forget                     as before, but for the lines below
instance set ID... [--disk 1|2] KEYS                                      --disk is 1 when it is left out
instance verify ID                                                        which installation runs, asked over SSM
```
- `instance verify` is the only command that runs something on a machine: `cat /etc/ec2-install-boot.json`, through SSM Run Command. It asks only when the last request has reached an installed OS, and compares the answer with `diskN/installed.json`. The answer is verified, mismatch or unverified. It is not stored, and it says nothing about the services of the OS.
- The machine page of the UI has the same check, and only Install and Boot. Its rules, such as installing on the disk that does not run, are in Go, in `machine_page.go`. The CLI does not have them.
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
                                                       install that disk, boot it. Without --disk: the disk that does not run. With one OS disk: disk 1.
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
- `deploy` without `--disk` is refused while the memory OS runs and two OS disks are attached. It prints both commands. It is also refused when status is `runs` or when `boot/` names an OS and the running disk is not certain. With one OS disk it takes disk 1.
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
- It needs `ec2:RebootInstances` and `ssm:DescribeInstanceInformation`. It runs no command on the machine. `instance verify` does.
- After `repair` it prints how to log in through SSM and how to mount the disk, and the three commands that can come next.

GRUB: stage 1 of disk 1 and stage 1 of disk 2 are both stored on disk 0, not on the OS disk, and both can point GRUB at disk0. Without that a broken OS could never get back to the memory OS.
It is a required test of every stage 1 image: with `hold` in S3 the machine must end in the memory OS.

## 12. Data and down time
The data disk is the opposite of an OS disk. An OS disk is filled from an OCI image and wiped for each new version. The data disk is made once, is never wiped or installed by this tool, and stays, whichever OS runs.
```
starts empty        a blank EBS volume. A script of STAGE0_SCRIPTS formats it with the label PERSISTENT, only when it is blank. The README has the example
starts filled       an EBS volume made from a snapshot of a data disk. The label comes along, so nothing else is needed
```
- The filesystem with the label `PERSISTENT` is mounted on `/data`. The install writes that line into the `fstab` of the OS, so attach the data disk before the install.
- It is not filled from an OCI image. A new version would then wipe the data, and an EBS snapshot already gives a disk its first content.
- Files that belong to a version of the program go into the OS image, not on the data disk.
- Boot, OS and data are whole disks, not partitions of one disk. Each can be snapshotted, detached or replaced alone.

Both OS share `/data`. Going back does not undo what the other OS changed there. Take a snapshot first when an upgrade changes a database.
The machine is down while it installs. Measured on a t3.small with one OS disk: 67 to 79 seconds from a running OS to SSM. A switch without an install is about 50 seconds, an estimate.

## 13. What this does not solve
- A stage 1 that does not load, or hangs before it reads S3. GRUB has no fallback. The machine must be built again.
- An OS that starts and then hangs. Nobody on the machine sees it. `workflow repair` brings the machine back to the memory OS.
- An OS disk whose volume somebody replaces. Disk 0 and the status still name the old OS. `workflow deploy` to that disk repairs it.
- `KERNEL_OPTIONS` that stop stage 1. The machine must be built again.
- Two people who change the same machine at the same moment. There is no lock.
- One workflow for many machines. A workflow takes one machine. The `instance` commands take many.

## 14. Original implementation plan
1. Stage 1 as an initramfs from the start, the refused switch, and `systemd.tty.term.console=dumb` (section 6 and 15). It needs `grub.cfg` of ec2-memory-os too.
   Done when the QEMU cases `2a 2b 2c 3 10` pass, the new case of section 6 passes, and 50 boots in a row of each of the three systems reach the OS. Only this step needs repeats: its faults would be a matter of timing.
2. ec2-memory-os: `grub.cfg` with the two disks and `options.cfg`, its test and README.
3. This repository: the lookup, the function of section 3, `check`, `self show`, and unit tests: all 160 combinations of the files, with the 13 states of section 2 as the only valid ones. E4 to E7 have their own tests.
4. Stage 0 and stage 1: disks, `boot/`, `nextboot`, the kernel options, the status. QEMU tests with the life cycle: install 1, install 2 beside it, switch, go back, both at once, a failed install, an OS that cannot start, `hold` from each disk.
5. The CLI, then the workflows, and the README.
6. The API and the UI.
7. New stage 1 images of Ubuntu and Rocky, whose README and tests use the new label.
ec2-memory-os and this repository go together: this repository builds from the published images of ec2-memory-os, and the new `grub.cfg` does not work with the old stage 0. So the images of
ec2-memory-os are built locally for the tests, and the two are merged one after the other when everything passes. Then the Ubuntu and Rocky images.
Later, only when the owner says so: a new AMI and one run on EC2.

## 15. The switch root: is it safe, and what can go wrong
Checked on 2026-12-26 in the systemd source, in bug reports, by a second reviewer, and with 400 boots in QEMU. All of them reached the OS. On EC2 it ran on one `t3.small`. No machine has run for days under load yet.

**It is the switch of an ordinary boot.** An ordinary initramfs also runs from RAM, mounts the disk, and lets PID 1 replace itself with the systemd on the disk. The kernel goes on running. Fedora CoreOS brings up the
network in its initramfs and reads its settings before the switch, at the first boot.

**The faults found all happen during the boot.** No report was found of a machine that switched root and panicked hours or days later because of it. After the switch no process and no file of stage 1 is left. What stays for the life of
the OS: the kernel and the command line of disk 0, and so SELinux off (`selinux=0`).

**Why not GRUB and the initramfs of the OS alone?** GRUB cannot read S3. With a broken OS nothing would read `hold`. The same check inside the initramfs of each distribution would have to be built and kept twice, for dracut and for initramfs-tools.

**Why not kexec by default?** A new kernel starts on hardware that the old one was using. On Nitro [repeated kexecs damaged memory](https://bugs.launchpad.net/ubuntu/focal/+source/linux/+bug/1869948), because the network card went on writing. It stays an option, `TRANSITION=kexec`.

Known risks:
1. **The boot waits for a key press.** systemd 257 and later asks the console for its size when PID 1 starts, and now and then waits for ever: [systemd 35499](https://github.com/systemd/systemd/issues/35499),
   [Fedora 2439826](https://bugzilla.redhat.com/show_bug.cgi?id=2439826). Rare, one in 400 boots in one test, more with a splash screen. Rocky 10 has 257 and Ubuntu 26.04 has 259. Rocky 9 has 252 and does not ask. Ordinary boots have it too.
   Our boots do send the question. `systemd.tty.term.console=dumb` stops PID 1 from asking, seen in the source of 257 and 259, and it [ended the fault for another project](https://github.com/omacom/omarchy-iso/pull/220). Not tried here yet. Until then: reboot through EC2.
2. **Two versions of systemd.** PID 1 of stage 1 hands its state to the systemd on the disk. An old one in RAM and a newer one on the disk [broke RHEL 7.8](https://access.redhat.com/solutions/4973191), since repaired.
   So stage 1 and the OS are always made from the same image, and a new systemd comes with a new image, not with an upgrade on the disk.
3. **PID 1 stops when it cannot restore its state** after `daemon-reexec`: [systemd-devel](https://lists.freedesktop.org/archives/systemd-devel/2020-November/045626.html). Section 6 removes that step. The switch itself hands over state as well, as in every ordinary boot.
4. **The network is lost after the switch**, when one network manager [takes over from another](https://bugzilla.redhat.com/show_bug.cgi?id=1829461). `switch-root.sh` clears addresses and state, and the OS asks for its own.
5. **PID 1 accepts the switch and then fails**, for example with a damaged OS disk. Nobody on the machine sees that. `workflow repair` brings back the memory OS.

Before a machine that matters runs on this: one machine for about a week on EC2, with the real work on it.
