# Two OS disks in one machine: the design

Status: the owner approved the layout and the table on 2026-12-26. Nothing of it is built yet.

One convention for every machine. A machine with one OS disk uses `disk1` only. With a second OS disk it can install the next OS
beside the one that runs, switch to it, and go back (blue/green). There is no schema and there are no colours in S3, the CLI or the code.

## 1. The bucket
```
definitions/<name>/definition.env     as before
scripts/<name>                        as before
instances/<instance id>/
├─ hold                 empty. Stay in the memory OS, do nothing. Wins over everything
├─ status               written by the machine (it was "report")
├─ boot/                at most one of these, empty
│  ├─ disk0             the memory OS. The same as no file
│  ├─ disk1             the first OS
│  └─ disk2             the second OS
├─ disk1/
│  ├─ definition.env    the keys as before, with DEFINITION=<name>
│  └─ install           empty. Wipe and install disk 1. Stage 0 deletes it when it is done
└─ disk2/               the same for disk 2
```
- `local` is gone. Deleting `install` does the same.
- Each disk has its own lookup, with the rules as before: `instances/<id>/disk<N>/definition.env`, then the definition it names or else that of the
  group-id tag, then `default`. So a machine that takes everything from its tag needs no `definition.env` of its own.
- S3 has no folders. An empty `boot/` or `disk2/` does not exist, and no placeholder is needed.

## 2. The rule
At each reboot: 1. `hold`? Stay, do nothing. 2. Install each disk that has `install`. 3. Boot what `boot/` says.

| # | hold | boot/ | disk1/install | disk2/install | Next reboot |
|---|---|---|---|---|---|
| 1 | yes | any | any | any | hold, touch no disk |
| 2 | no | disk0 or none | no | no | hold |
| 3 | no | disk0 or none | yes | no | install 1, then hold |
| 4 | no | disk0 or none | no | yes | install 2, then hold |
| 5 | no | disk0 or none | yes | yes | install both, then hold |
| 6 | no | disk1 | no | no | boot 1 |
| 7 | no | disk1 | yes | no | install 1, boot 1 |
| 8 | no | disk1 | no | yes | install 2, boot 1 |
| 9 | no | disk1 | yes | yes | install both, boot 1 |
| 10 | no | disk2 | no | no | boot 2 |
| 11 | no | disk2 | yes | no | install 1, boot 2 |
| 12 | no | disk2 | no | yes | install 2, boot 2 |
| 13 | no | disk2 | yes | yes | install both, boot 2 |

Everything else is an error:
- E1 `boot/` has more than one file, or a file with another name.
- E2 `boot/` names a disk that has no OS and no `install`. The status says which disks have an OS. Without a status the utility says that it cannot tell, which is a warning.
- E3 `install` is there, and the definition of that disk is broken, lacks an image, or names a script that does not exist.
- E4 `boot/disk2` or `disk2/install` is there, and EC2 shows no volume at `/dev/sdc` or `/dev/xvdc`.
- E5 the folder of the instance has an object that is not in the convention. The message has the `aws s3api delete-object` command for it.

With `hold` the row is 1, and the errors are still reported.

## 3. Who enforces it
S3 enforces nothing. The Go utility does, with one function that takes one machine and returns the row of the table and the errors.
`check`, `instance show`, `instance list`, the API and every command that writes use that same function.
- A command that writes works out the result first. When the write would add an error, it writes nothing, says which file is wrong and what to run, and exits 1.
  An error that was there before does not stop the write, so that two mistakes can be repaired one after the other.
- `hold`, `clear-install` and `boot --disk 0` always write, because they only make a machine safer.
- After the write it lists and reads the folder again, not from its cache, and runs the function on what S3 has now. Each error that is there is printed with what to run, and the command exits 1.
  No reboot follows an error, except that `hold --reboot` reboots, because hold wins over every error.
- `definition set`, `script set` and `script delete` do this for the machines that use what they changed.
- The machine does not trust the bucket either: with E1, or with E2 to E4 on a disk that it must install or boot, it stays in stage 0 and the status says why. It ignores E5.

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
`/disk1/` and `/disk2/` on disk 0 each hold `stage1-vmlinuz`, `stage1-initrd.img` and `image`. `image` is the name of the installed stage 2. It is deleted before
the first write of an install and written last, so it is also the sign that the install of that disk is complete.
```
if [ -e /stage0.true ]; then       stage 0
elif [ -e /boot-disk2 ]; then      /disk2/stage1-*   eib.disk=2
else                               /disk1/stage1-*   eib.disk=1
fi
```
Nothing rewrites `grub.cfg`. Only stage 0 makes and removes `/boot-disk2`, always while `/stage0.true` is there.

GRUB cannot read S3. The OS of a disk never starts before stage 1, which lives on disk 0, has read S3. So S3 and disk 0 can differ only until the next reboot.

## 6. Stage 1
It reads its disk from `eib.disk`, and then S3. It hands over to stage 0 when there is `hold`, any `install`, no `boot/` file, or a `boot/` that is not exactly its own disk.
Otherwise it boots stage 2 from the disk with the label of its disk, by switchroot or kexec as before. When it cannot, it writes the reason into `/stage0.true` and reboots, as before.
A mistake in the definition of the other disk does not matter to it.

## 7. Stage 0
```
├─ hold                       stay, touch no disk
├─ error E1                   stay and say why
├─ a reason in /stage0.true, and nothing to install     empty the flag, say the reason and stay once, as before
├─ for disk 1, then disk 2, if it has install
│  ├─ its STAGE0_SCRIPTS, or the built-in install of that disk. EIB_DISK tells the scripts the number
│  └─ the other disk is not touched. A failure stops here: stay and say why
├─ boot/ is disk0 or none     stay
├─ nothing was installed      run the STAGE0_SCRIPTS of the disk that boots, as before
└─ start stage 1 of the disk in boot/. It has no complete install: stay and say so
```

A script calls `boot.sh --built-in` as before. That call installs only the disk in `EIB_DISK`, or, with nothing to install, notes that the machine may leave.
When the scripts of a disk end and its `install` is still there, stage 0 stays and says so, and the next disk is not installed.

## 8. Stage 0 starts stage 1 by kexec
Stage 0 starts stage 1 with kexec in place of a reboot through GRUB, and `/stage0.true` stays on disk 0, empty. Stage 1 removes the flag after its checks, just before it
starts stage 2. When a stage 1 hangs, an EC2 reboot ends in stage 0, so S3 still controls the machine and the other disk can be booted.
It needs `kexec-tools` in stage 0. The kernel command line is that of stage 0 itself (`/proc/cmdline`) without `BOOT_IMAGE=` and with `eib.disk=N`, so it has what `grub.cfg` has. A test compares the two.

## 9. The status
`instances/<id>/status`: the first line as in the report before (`<time> <commit> <word>`), then `BOOT=`, `DISK1=` and `DISK2=`, then the last lines of the log.
`BOOT` is the disk that stage 0 started last. `DISK1` and `DISK2` are the installed images, empty for none. With `hold` no disk is mounted, so these three
lines are taken over from the status before.
`instance show` and `instance list` compare `boot/` with `BOOT` and say `in sync` or `needs a reboot`.

## 9a. What the Go program gives the boot scripts
This is the seam between the two. `self show` reads definitions only for a disk that has `install` or that `boot/` names, and never fails for a mistake in the bucket.
The machine reads the three fixed keys in `boot/`, so it needs no right to list.
```
INSTANCE_ID=i-0abc123
HOLD=yes|no               with yes, the lines below may be empty
BOOT=disk0|disk1|disk2    disk0 when there is no file
PROBLEM=                  E1: more than one file in boot/. Else empty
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
instance install ID... [--disk 1|2] [--boot] [--reboot] [--yes]     --disk is 1 when it is left out. --boot also sets boot/ to that disk
instance clear-install ID... [--disk 1|2] [--reboot] [--yes]
instance boot ID... --disk 0|1|2 [--reboot] [--yes]                 writes one file in boot/ and removes the others
instance hold, clear-hold, reboot, show, list, forget               as before
instance set ID... [--disk 1|2] KEYS                                --disk is 1 when it is left out
```
- `install --boot` writes `boot/` first and `install` last.
- An install on the disk that runs warns that this OS is wiped and needs `--yes`.
- An install without `boot/` prints that the machine will hold after it.
- `instance local` and `clear-local` are gone.

## 11. Data and down time
Both OS share `/data`. Going back does not undo what the other OS changed there. Take a snapshot first when an upgrade changes a database.
The machine is down while it installs. Measured on a t3.small with one OS disk: 67 to 79 seconds from a running OS to SSM. A switch without an install is about 50 seconds, an estimate.

## 12. Order of the work
1. ec2-memory-os: `grub.cfg` with the two disks, its test and README.
2. This repository: the lookup, the function of section 3, `check`, `self show`, and unit tests: all 64 combinations of hold, the files in `boot/` and the two `install` files give 32 times hold, 16 times a row from 2 to 13, and 16 times E1. E2 to E5 have their own tests.
3. Stage 0 and stage 1: disks, `boot/`, kexec, the status. QEMU tests with the life cycle: install 1, install 2 beside it, switch, go back, both at once, a stage 1 that hangs.
4. The CLI and the README.
5. The API and the UI.
6. New stage 1 images of Ubuntu and Rocky, whose README and tests use the new label.
ec2-memory-os and this repository go together: this repository builds from the published images of ec2-memory-os, and the new `grub.cfg` does not work with the old stage 0. So the images of
ec2-memory-os are built locally for the tests, and the two are merged one after the other when everything passes. Then the Ubuntu and Rocky images.
Later, only when the owner says so: a new AMI and one run on EC2.
