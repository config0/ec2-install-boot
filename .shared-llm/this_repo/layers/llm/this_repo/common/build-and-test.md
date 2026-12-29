## Build and test

Everything runs through `task`, in Docker. No bare `go`, `gofmt` or `docker build`. `task --list` shows all targets.

```
task unit                    Go tests, gofmt and vet, for the full build and the stage 1 build
task fmt                     format the Go files
task build                   kernel, initramfs, disk.raw and the CLI, into out/
CASES="2a 4" task qemu       boot out/disk.raw through the stages, against a fake AWS. Needs /dev/kvm and a task build before it
task test                    unit tests, CLI image, and all QEMU cases
task ui-test                 click through the UI in a browser, against the demo
task ui-demo                 the UI on 127.0.0.1:8484 with sample machines
```

- Go change: `task unit`. Boot script, GRUB or image change: also `task build` and the QEMU cases that it touches. UI or API change: also `task ui-test`.
- One pass of a boot case is enough. Do not repeat boots to prove that something works.
- Before you run, read or add a QEMU case, use the `ec2-boot-test` skill. Its source is `.shared-llm/this_repo/layers/skills/this_repo/ec2-boot-test/workflow.md`.
- **No real AWS.** No EC2 machine, no AMI and no other AWS call unless the owner asks for it in this session. The tests use the fakes.
