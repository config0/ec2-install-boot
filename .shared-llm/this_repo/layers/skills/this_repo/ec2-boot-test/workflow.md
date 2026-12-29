# Boot test of ec2-install-boot

`test/boot.sh` boots `out/disk.raw` in QEMU, next to a fake AWS and a fake registry. The test acts as the operator and uses the CLI. It reads the serial log, the fake S3 folder and
the disks to see what the machine did.

## Run

```
task build                       after every change to Go, rootfs/, stage0/ or the memory OS
CASES="2 4" task qemu            2 runs 2a, 2b and 2c. 2a runs only that one
JOBS=4 task qemu                 all cases, 4 machines at a time. Each takes 2 GB of RAM
```

- The variable `all` at the top of `test/boot.sh` has the names of the cases.
- `task qemu` builds stage 1 again by itself. It does not build `out/disk.raw` again.
- The three OS pairs are `2a` Rocky 10, `2b` Ubuntu and `2c` Rocky 9. The others mostly use a small test image.
- After a change to stage 1, run at least `2a 2b 2c 3 4 10`. After a change to the memory OS, all cases.
- Run each case once. A pass is a pass.

## Read a failure

A failed case prints the whole serial log, then the commands of the operator, then `FAIL: <case>: <why>`.

1. Read the `FAIL` line, then the lines that begin with `ec2-install-boot:`. They say what each stage did, in order.
2. Find which stage ran last: `BOOT_IMAGE=/stage0-vmlinuz` is the memory OS, stage 1 uses `BOOT_IMAGE=/disk1/stage1-vmlinuz` or `BOOT_IMAGE=/disk2/stage1-vmlinuz`.
3. Decide whether the machine is wrong or only the log. Terminal codes and kernel messages can cut into a line of the serial port, and the test then misses a pattern
   although the machine is healthy. The lines after it show whether the OS came up.
4. Compare `out/disk.raw` with your change. An old build is a common cause.

## Traps

- **`kho=off` must stay on the kernel command line.** Without it the Ubuntu 26.04 AWS kernel reserves more than half of a 2 GB machine, and the memory OS does not boot.
- **The test edits its copy of `grub.cfg`.** It adds the fake AWS endpoints once after `kho=off` in `set common=`. It checks that all three kernel lines use `$common`.
- **The memory OS comes from the published image.** `Dockerfile` builds from `docker.io/config0/ec2-memory-os`, tags `latest` and `pack`. To test an unpublished one, build it locally
  under these same names, and check that `out/disk.raw` has the new `grub.cfg`. Remove the local tags afterwards.
- **Local images can disappear** when the computer cleans up unused ones. Build right before use.
- **EBS names do not exist in QEMU.** What depends on `/dev/sdb` or `/dev/sdc` is covered by unit tests, and proven only on EC2.

## Add a case

Put its name in `all`, at the end when it is short, because the position gives the instance id. Add a branch in the `case` at the bottom.
Use the helpers that are there: `pair`, `orders`, `predicts`, `boot`, `rebooted`, `expect`, `refuse`, `reports`. Check the end state, in S3, on the disks or by the probe in the OS, and not only a log line.
End with one `PASS:` line that says what was proven.
