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

**The Go utility enforces consistency.** Operators can see requests by listing S3 keys or running `find` on a local copy.
Keep the rules in Go, shared by the CLI, the optional local HTTP API and the UI. Other tools can write S3 directly.
Those writers must follow the file contract. Do not require an API server or try to prevent every manual edit.

Fail loud. On invalid S3 input the Go utility names the offending files and writes nothing. Emergency `hold` still wins.
Stage 1 returns to the memory OS. The memory OS explains the problem and installs nothing.

**Review the normal path.** Show how an operator or boot stage reaches the failure, how likely it is and what recovery leaves at risk.
Judge HTTP findings against supported Go operations and documented behavior. For unusual input, explain which client would send it and why.
Operators test each OCI image pair with the Go utility on a disposable machine before wider deployment.
An install deliberately wipes the selected OS disk. Distinguish an unintended wipe from a failed install.
Operators can set `hold` and reboot to regain access through the memory OS. Recovery cannot restore erased data.
Accept rare states a reboot or reinstall resolves. Add no guard for a rare case unless the owner asks.
