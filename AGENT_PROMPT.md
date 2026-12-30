# Install and test ec2-install-boot on my laptop

Install the native CLI from Docker Hub and verify it locally. Use the first shell block under
[Install from Docker Hub](README.md#install-from-docker-hub). Without a checkout, fetch the
[raw README](https://raw.githubusercontent.com/config0/ec2-install-boot/main/README.md)
and find the same heading. Read the block before running it. Stop before the AWS examples.

Do not clone, build, publish, use sudo or change shell startup files. Never contact AWS.
Do not request, inspect or print credentials, profiles, tokens or environment dumps.

1. Check the OS and CPU with `uname -s` and `uname -m`. Confirm Docker is running.
   Check `command -v ec2-install-boot` and `$HOME/.local/bin/ec2-install-boot` first.
   If either reveals an existing command, file or symlink, stop and ask before replacing,
   shadowing or running it. Report any missing prerequisite instead of installing it.
2. Run the README install block. On success, set PATH for the current shell as shown there.
   Verify the command resolves to the installed file. Run the installed file by absolute path
   with `version` and then `--help`. Require both to exit successfully. Check the commit
   matches the staged copy and the help starts with `usage: ec2-install-boot`.
   Verify help lists `instance boot` with `--disk 0|1|2` and `instance install` with
   `--disk 1|2|1,2`. Report the version and path if either is missing. Do not run a boot or install.
   The CLI version identifies the laptop utility. It cannot tell you which memory OS an AMI contains.
3. Optionally check the UI as described below. Report the platform, install path, actual
   version, help result and UI result or reason skipped. Include any PATH step still needed
   and any failure or cleanup problem. Keep the report short.

## Optional local UI check

Choose a free port on 127.0.0.1 and set `port` to its number. Set `scratch` to a new empty
temporary directory. Start the installed CLI as a child process with only the settings below.

```sh
env -i HOME="$scratch" AWS_REGION=us-east-1 \
  AWS_ACCESS_KEY_ID=fake AWS_SECRET_ACCESS_KEY=fake \
  AWS_EC2_METADATA_DISABLED=true AWS_ENDPOINT_URL=http://127.0.0.1:1 \
  "$HOME/.local/bin/ec2-install-boot" ui --bucket local-test --listen "127.0.0.1:$port" &
pid=$!
```

Keep the child in the same shell. Allow a few seconds for startup and confirm your child
is still running. Use `curl -q --noproxy '*' --max-time 5` without redirects to GET only
`http://127.0.0.1:$port/` and `http://127.0.0.1:$port/api/version`. Require HTTP 200 for both,
the page title `ec2-install-boot` and a JSON `commit` matching the CLI version. Never open a
browser or run the page's JavaScript. It calls other APIs.

Arrange cleanup before starting. Even on failure or interruption, stop only your own UI child
by its saved PID if still running, wait for it and remove your temporary directory.
