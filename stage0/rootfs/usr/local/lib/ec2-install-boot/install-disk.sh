# Per-disk boot files on disk 0 during install. Caller mounts disk 0 at $disk0, sources
# boot-disk.sh, and defines die(), say() and unpack().

check_install_disk() {
  [[ $1 = disk1 || $1 = disk2 ]] || die "unknown OS disk $1"
}

# Read the stage 1 files back from disk for the checksum.
drop_disk_caches() { echo 1 > /proc/sys/vm/drop_caches; }

# begin_install <diskN>: drop the completion marker before any other install write.
begin_install() {
  local diskN=$1 dir
  check_install_disk "$diskN"
  dir=$disk0/$diskN
  rm -f "$dir/image" && sync -f "$disk0" ||
    die "cannot clear the completion marker for $diskN"
}

stage1_boot_files_ready() {
  local diskN=$1 dir file
  check_install_disk "$diskN"
  dir=$disk0/$diskN
  for file in stage1-vmlinuz stage1-initrd.img; do
    [ -f "$dir/$file" ] && [ -s "$dir/$file" ] || return 1
  done
}

# write_disk_stage1 <diskN> <stage1_image>: stage 1 payload for one OS disk on disk 0.
write_disk_stage1() {
  local diskN=$1 image=$2 dir new
  check_install_disk "$diskN"
  dir=$disk0/$diskN
  new=$dir/stage1.new
  say "writing the stage 1 files of $image to $diskN on disk 0"
  rm -rf "$new" && mkdir "$new" || die "cannot prepare $new"
  unpack "$image" "disk 0 ($diskN)" : "$new" stage1-vmlinuz stage1-initrd.img stage1.sha256 ||
    die "cannot unpack $image onto disk 0 ($diskN)"
  sync -f "$disk0" && drop_disk_caches || die "cannot prepare to verify the stage 1 files on $diskN"
  (cd "$new" && sha256sum --quiet -c stage1.sha256) ||
    die "the stage 1 files of $image on disk 0 ($diskN) do not match stage1.sha256"
  mv -fT "$new/stage1-initrd.img" "$dir/stage1-initrd.img" &&
    mv -fT "$new/stage1-vmlinuz" "$dir/stage1-vmlinuz" &&
    rm -rf "$new" && sync -f "$disk0" || die "cannot install the stage 1 files on $diskN"
  say "wrote the stage 1 files of $image to $diskN on disk 0"
}

# The Go utility gives both boot scripts one line per setting.
disk_setting() {
  check_install_disk "$1"
  value "${1^^}_$2"
}

disk_install_requested() {
  [ "$(disk_setting "$1" INSTALL)" = yes ]
}

# Retain the checked devices for the install loop. Nothing under disk 0 or on
# either OS disk changes until all requested disks have passed these checks.
declare -A install_device=()
preflight_installs() {
  local target next n broken s1 s2
  install_device=()
  next=$(value NEXTBOOT)
  if [ -n "$next" ]; then
    check_install_disk "$next"
    if ! disk_install_requested "$next" && ! complete_os "$next"; then
      die "nextboot is $next but that disk has no complete OS and is not being installed"
    fi
  fi

  for target in disk1 disk2; do
    disk_install_requested "$target" || continue
    n=${target#disk}
    broken=$(disk_setting "$target" BROKEN)
    [ -z "$broken" ] || die "disk $n cannot be installed: $broken"
    s1=$(disk_setting "$target" STAGE1_IMAGE)
    s2=$(disk_setting "$target" STAGE2_IMAGE)
    [ -n "$s1" ] && [ -n "$s2" ] || die "disk $n install has no stage 1 or stage 2 image"
    install_device[$target]=$(find_os_disk "$n") && [ -n "${install_device[$target]}" ] ||
      die "cannot find the disk for OS $n"
  done
  if [ "${#install_device[@]}" = 2 ] && [ "${install_device[disk1]}" = "${install_device[disk2]}" ]; then
    die "disk 1 and disk 2 would use the same device ${install_device[disk1]}"
  fi

  for target in disk1 disk2; do
    [ -n "${install_device[$target]:-}" ] || continue
    s1=$(disk_setting "$target" STAGE1_IMAGE)
    s2=$(disk_setting "$target" STAGE2_IMAGE)
    say "looking up $s1 and $s2 for $target"
    # Keep exit 75 for the boot script's network retry loop.
    ec2-install-boot lookup "$s1" "$s2" || exit $?
    mkdir -p "$work/$target" || die "cannot prepare $work/$target"
    fetch "$work/$target/stage0.d" "$(disk_setting "$target" STAGE0_SCRIPTS)" || exit $?
    fetch "$work/$target/stage2.d" "$(disk_setting "$target" STAGE2_SCRIPTS)" || exit $?
  done
}

# finish_install <diskN> <stage2_image> <transition> <kernel_options>: after stage 2 succeeded.
finish_install() {
  local diskN=$1 stage2_image=$2 transition=$3 kernel_options=$4 dir
  check_install_disk "$diskN"
  dir=$disk0/$diskN
  stage1_boot_files_ready "$diskN" ||
    die "cannot finish install on $diskN: stage 1 files are missing or empty"
  printf '%s\n' "$transition" > "$dir/transition.new" &&
    mv -fT "$dir/transition.new" "$dir/transition" ||
    die "cannot write $dir/transition"
  write_kernel_options "$diskN" "$kernel_options"
  # Persist the boot files and image name before the final rename makes the OS bootable.
  printf '%s\n' "$stage2_image" > "$dir/image.new" &&
    sync -f "$disk0" &&
    mv -fT "$dir/image.new" "$dir/image" ||
    die "cannot write $dir/image"
  sync -f "$disk0" || die "cannot sync $dir/image"
  say "finished install on $diskN: $stage2_image"
}

# complete_install_request <diskN>: after one disk's install succeeded (section 7).
complete_install_request() {
  local diskN=$1 id next
  check_install_disk "$diskN"
  id=$(value INSTANCE_ID)
  [ -n "$id" ] || die "INSTANCE_ID is missing"
  # The first install of a pair leaves nextboot for the second one.
  if [ "$diskN" = disk1 ] && disk_install_requested disk2; then
    next=
  else
    next=$(value NEXTBOOT)
  fi
  if [ -n "$next" ]; then
    check_install_disk "$next"
    ec2-install-boot self delete "instances/$id/$next/nextboot" || exit $?
  fi
  ec2-install-boot self delete "instances/$id/$diskN/install" || exit $?
  if [ -n "$next" ]; then
    ec2-install-boot self boot "$next" || exit $?
  fi
}

# install_builtin <diskN>: one disk through write_disk_stage1, install_os and finish_install.
# The caller runs begin_install first. No S3 writes and no reboot.
install_builtin() {
  local target=$1 disk_dev n label stage2 transition kernel_opts stage1
  check_install_disk "$target"
  disk_install_requested "$target" || die "built-in install is not requested for $target"
  disk_dev=${install_device[$target]:-}
  [ -n "$disk_dev" ] || die "built-in install on $target has no device from preflight"
  n=${target#disk}
  label=DISK$n
  stage1=$(disk_setting "$target" STAGE1_IMAGE)
  stage2=$(disk_setting "$target" STAGE2_IMAGE)
  transition=$(disk_setting "$target" TRANSITION)
  kernel_opts=$(disk_setting "$target" KERNEL_OPTIONS)
  write_disk_stage1 "$target" "$stage1"
  install_os "$stage2" "$disk_dev" "$transition" "$label" "$n" "$work/$target/stage2.d"
  finish_install "$target" "$stage2" "$transition" "$kernel_opts"
}
