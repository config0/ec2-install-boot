# ec2-install-boot

A boot system for x86 Nitro EC2 instances, controlled only by files in S3 and one Go utility. Every boot first lands in a small
OS that runs from RAM and reads S3 to learn what to do: start the installed OS, install it again, or stay for a repair.

**The goal.** Manage EC2 machines from one place, by nuke and redo. An installed OS is never repaired in place by this tool. It is wiped
and installed again from an OCI image. Whatever happens to it, the machine can be sent back to the memory OS, where SSM works. Nobody needs the serial console.

## Who does what

```
GO UTILITY   ec2-install-boot. On the operator's computer it writes S3 and reboots machines through EC2.
             The same program is inside the memory OS, and a small build of it is inside stage 1
GRUB         on disk 0. Starts the memory OS or stage 1. Never reads S3
MEMORY OS    stage 0. A whole Ubuntu that runs from RAM, with SSM. The only one that installs
STAGE 1      a small system in RAM, made from the image of the OS it starts. Reads S3 at every boot,
             then starts the OS by switch root or kexec, or goes back to the memory OS
STAGE 2      the installed OS on its own disk
```

Always say which of these acts. "It reboots" or "the machine writes" is not clear enough, in code comments, docs and messages.

## The four repositories

All are public, under `github.com/config0`.

- `ec2-install-boot`, this one: the Go utility with its API and UI, the boot scripts of stage 0 and stage 1, the QEMU test, the docs.
- `ec2-memory-os`: the base image of the memory OS, `grub.cfg`, and the tool that packs an image into a kernel and an initramfs. This repository builds from its published images.
- `ec2-boot-image-ubuntu` and `ec2-boot-image-rocky`: sample OS images, and the stage 1 made from each.

## Where to look

- `README.md`: what an operator does, and the bucket as it is now. The files in the bucket are the contract, and any tool may write them.
- `docs/two-os-disks-design.md`: the next layout, two installed OS side by side. `docs/two-os-disks-scenarios.md` has every way from a start to an end.
  Until its steps are built, the code and the README describe one OS disk, and that is no mistake.
- `docs/own-images.md`: what an own OS image must have. `docs/user-stories.md`: what the UI test clicks through.

```
*.go                  the Go utility, one flat package. See "Structure"
ui/static/            the UI. It calls the API and has no logic of its own about S3
rootfs/               boot.sh, shared by the memory OS and stage 1
stage0/rootfs/        what the memory OS does
stage1/               what stage 1 does. slim.sh makes its image small
test/boot.sh          the QEMU cases
test/fakeaws, fake    the fake AWS for the Go tests, and the fake AWS with a registry for QEMU and the UI
examples/             an own image, and an AMI built by a GitHub Action
```
