## Stay with the design of this repository

The design was decided with the owner. Build what is written. When it does not work as written, stop and ask the owner. Do not change it on the way, and
do not bend it to how another product or distribution does it. A review finding counts only when it shows that the code breaks this design or the normal path.

Decided, do not propose these again:

- **S3 is the only control.** No second channel, no database, no agent of our own that listens.
- **GRUB stays simple.** No fallback, no counting of failed boots, and nothing rewrites `grub.cfg`.
- **`hold` wins over everything**, and must always bring the machine to the memory OS, from every stage 1.
- **Whole disks, not partitions**, for boot, OS and data.
- **Switch root is the default.** Kexec is an option for an OS that must run its own kernel.
- **The program has no login of its own.** The UI listens on the loopback address only, and AWS rights decide the rest.
- **Greenfield.** No old layouts to support. Remove what a change replaces, and do not write about earlier versions in code or docs.

Keep to the normal path. No feature, option or guard for a rare case unless the owner asks for it. A rare inconsistent state that a reboot or a new install repairs is accepted.

Fail loud. When S3 is not valid, the Go utility writes nothing and says which file is wrong. The machine then installs nothing, ends in the memory OS and says why.
