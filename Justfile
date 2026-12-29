install dir=(env_var("HOME") / ".local/bin"):
    task ui-bin
    install -D -m 0755 -t {{quote(dir)}} out/ec2-install-boot
