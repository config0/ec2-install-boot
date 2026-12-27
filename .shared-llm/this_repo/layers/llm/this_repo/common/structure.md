## Structure

The Go utility is one package, `main`, on purpose. Do not split it into packages. Each file is a module with one job:

```
main.go, commands.go             entry point, the table of commands, and the usage. Wiring only
instances.go, check.go, ui*.go   what the operator runs, by CLI or by API
machine.go, definitions.go       what the bucket and EC2 say about one machine or one definition
convention.go                    the files in the bucket and the lookup of the settings. No AWS client here
account.go, aws.go, registry.go  the outside: S3, EC2, SSM, the metadata service, the OCI registries
report.go                        what the memory OS writes for people to read
```

- The CLI, the API and the UI go through the same functions. A rule lives in one place, never once in the CLI and again in the UI.
- **Between Go and the boot scripts there is one seam:** the lines that `self show` prints. The scripts compare whole lines, so a change there is a change on both sides, in the same commit.
- **Stage 1 must stay small.** Files with `//go:build !stage1` are not in it. The unit tests fail when the stage 1 build links EC2, SSM, ECR or the registry client.
- The usage block in `README.md` is the output of `--help`. A unit test compares the two.
- A boot script says each thing it does in one line. The QEMU test and the operator read these lines, so change the test with the text.
