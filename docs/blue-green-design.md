# Blue/green in one machine: the design

Status: a design. Nothing of it is built.

Two schemas. Schema 1 is the regular machine as the README describes it. Schema 2 has two OS disks, blue and green.

## 1. The variable
- `SCHEMA=2` in `definitions/<name>/definition.env`. `SCHEMA=1`, or no `SCHEMA`, is a regular machine. Any other value is an error, and nothing is written.
- One definition is one kind of machine. A bucket can hold definitions of both kinds. A machine gets its schema from the definition it uses.
- `instances/<id>/definition.env` cannot set `SCHEMA`. It may only have the keys of the schema of its definition.
- `definitions/default/definition.env` fills missing keys only for machines of its own schema.

## 2. The bucket
```
Schema 1 (as today)                      Schema 2
definitions/<name>/definition.env        definitions/<name>/definition.env
  STAGE0_SCRIPTS                           SCHEMA=2
  STAGE1_IMAGE                             STAGE0_SCRIPTS
  STAGE2_IMAGE                             BLUE_STAGE1_IMAGE    GREEN_STAGE1_IMAGE
  STAGE2_SCRIPTS                           BLUE_STAGE2_IMAGE    GREEN_STAGE2_IMAGE
  TRANSITION                               BLUE_STAGE2_SCRIPTS  GREEN_STAGE2_SCRIPTS
                                           BLUE_TRANSITION      GREEN_TRANSITION
instances/<id>/                          instances/<id>/
  hold      empty                          hold      empty
  local     empty                          local     empty
  install   empty                          install   one word: blue or green. What to install. Stage 0 deletes it
                                           boot      one word: blue or green. What to boot. No file means blue
  report                                   report
```
- `install` and `boot` are independent. Installing green does not boot green.
- Precedence stays hold, local, install. `local` ignores `install` and boots the colour in `boot`.
- A file or key of the other schema is an error, in `check`, in the CLI and on the machine, before any write: a `boot` file or a colour in `install`
  on schema 1, an empty `install` or a plain `STAGE1_IMAGE` on schema 2. `hold` still works with such a mistake.
- An install looks only at the images and stage 2 scripts of its own colour. A definition with blue only is fine: green can come later.

| Step | boot | install | Disk 1 / disk 2 after it | Runs |
|---|---|---|---|---|
| New machine | - | - | empty / empty | stage 0 waits |
| First install | - | blue | A / empty | blue |
| Deploy green, keep blue | - | green | A / B | blue |
| Switch | green | - | A / B | green |
| Go back | blue | - | A / B | blue |
| Next deploy, with the switch in the same reboot | green | green | A / C | green |

## 3. Disks
| Disk | EBS name | Label | |
|---|---|---|---|
| 0 | /dev/xvda | BOOT_CTRL | GRUB, stage 0, a stage 1 for each colour |
| 1 blue | /dev/sdb | BLUE | in the AMI already |
| 2 green | /dev/sdc | GREEN | the operator attaches it |
| 3 data | any other name, such as /dev/sdf | PERSISTENT | as today |

In schema 2 stage 0 takes the disk by its EBS name (it reads that name today to sort blank disks). It installs only when that disk is blank or already has the
label of that colour. No disk at sdc: error, so a blank data disk is never taken for green. Schema 1 finds its disk as today (TARGET_ROOT).

## 4. Disk 0 and GRUB
The same AMI and the same `grub.cfg` for both schemas. Nothing rewrites `grub.cfg`:
```
if [ -e /stage0.true ]; then       stage 0
elif [ -e /boot-blue ]; then       /blue/stage1-vmlinuz   eib.slot=blue
elif [ -e /boot-green ]; then      /green/stage1-vmlinuz  eib.slot=green
else                               /stage1-vmlinuz        (schema 1)
fi
```
- Only stage 0 writes `/boot-blue` and `/boot-green`. It creates the first one, and later renames one into the other, always while `/stage0.true` is there. A power cut then boots stage 0 again.
- `grub.cfg` comes from ec2-memory-os. So the order of the work is ec2-memory-os, this repository, a new AMI. Schema 2 needs a machine launched from that AMI.
- A pair of stage 1 is 55 to 61 MB. Disk 0 has 1.7 GB free.

## 5. Stage 1
It reads its colour from the kernel command line, and S3 in this order: hold, another colour in `boot`, local, install. Hold, another colour and install hand over to stage 0. Otherwise it
mounts the disk with the label of its colour and boots stage 2 by switchroot or kexec, as today. It never changes the colour itself. The label of the colour is also the one in fstab
and in `root=` for kexec. The stage 1 script is part of the image, so the Ubuntu and Rocky pairs are built again.

## 6. Stage 0
```
├─ hold                 stay, touch no disk
├─ schema mistake       say the file and stay, before any script or write
├─ STAGE0_SCRIPTS       as today
├─ install (no local)   write stage 1 of that colour to disk 0 and stage 2 to its disk. The other colour is not touched. Delete install
└─ then                 the colour in boot has a complete install: select it and start its stage 1 (section 11). If not: stay and say so
```
- It does what `install` says, also over the colour that runs. The file names the colour, so the operator named the disk. The CLI warns and asks first.
- When an install of green fails, the machine stays in stage 0 and says why, as today. Blue is intact: `instance clear-install ID --reboot` starts it.
- Changing the schema of a machine: launch a fresh one. Stage 0 refuses when disk 0 has the stage 1 of the other schema. The disk labels protect the OS disks too: a disk
  with data and another label is never wiped.

## 7. Down time (t3.small; measured on schema 1, except the switch)
| | Seconds from reboot until SSM answers |
|---|---|
| Plain reboot | 24 to 26 |
| Install, from a running OS | 67 to 79 |
| Switch or go back, no install | about 50, derived: the same three boots without the install |
Two colours never run at the same time. It gives a fast way back, not zero down time. Installing from the running OS would save about 25 seconds: not built.

## 8. CLI
```
definition create web --schema 2
definition set web --color green --stage1-image IMAGE --stage2-image IMAGE
instance install i-1 --color green --reboot            install green, keep booting what boots now
instance install i-1 --color green --switch --reboot   install green and boot it
instance switch  i-1 --color blue --reboot             go back
```
- `--color` and `switch` are needed in schema 2 and refused in schema 1. A person with regular machines never sees a colour.
- `instance install` over the colour that stage 0 selected last (the report says it, not the file `boot`) needs `--yes` and says that the OS that runs is wiped. `switch` with a pending `install` is refused, as `reboot` is today.
- `instance show` and `instance list` add the schema, the colour that boots, and what is installed on blue and on green.

## 9. Report
Stage 0 adds the schema, the selected colour, and the image installed on each colour (it keeps that in a small text file in `/blue` and `/green` on disk 0:
deleted before the first write of an install, written last, so it is also the sign that the install is complete). No agent in stage 2. While `boot` and the selected colour in the report differ,
`instance show` says `has not reached stage 0 yet`.

## 10. API and UI: last. The same words: a colour in install, and a switch action.

## 11. A stage 1 that does not start
Without this section: when the stage 1 kernel of an image does not start, the machine hangs before anything reads S3, and only a rebuild from the AMI helps. Blue/green makes that worse: the operator
switches to green, its stage 1 hangs, and blue is intact but cannot be reached from S3.

So, for both schemas, stage 0 starts stage 1 with kexec in place of a reboot through GRUB, and `/stage0.true` stays on disk 0, empty. Stage 1 removes the flag after all its checks, just before it starts stage 2.
- Stage 1 hangs: put `hold`, the other colour or a new `install` in S3 and reboot with EC2. The machine lands in stage 0. A reboot without a change tries the same stage 1 again.
- No logic in GRUB, and one GRUB boot less in every install and switch. Plain reboots go through GRUB as before.
- Limit: a stage 1 that starts by kexec and then does not start from GRUB still needs a rebuild.
- Needs: `kexec-tools` in stage 0, the same kernel command line as in `grub.cfg` (a test compares them), new stage 1 images.
- An early version of this kit started Ubuntu, Rocky 9 and Rocky 10 by kexec from the memory OS on a t3.small. This exact step runs in QEMU first and then needs one run on EC2.

## 12. Data
Blue and green share `/data`. Going back to blue does not bring back what green changed there. Take a snapshot before green upgrades a database.

## 13. Order of the work
1. ec2-memory-os: `grub.cfg` with the colours.
2. Stage 0 starts stage 1 by kexec and stage 1 removes the flag. Schema 1 only, all QEMU tests green.
3. `SCHEMA`, the colour keys, `boot` and `install` in the lookup, and `check`.
4. Stage 0 and stage 1 for schema 2, with the table of section 2 as a QEMU test, and a regular machine beside it.
5. The CLI, its tests and the README. 6. New Ubuntu and Rocky pairs. 7. API and UI. 8. One run on EC2.
