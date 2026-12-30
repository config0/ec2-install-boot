# The memory OS runs when GRUB has no OS disk selected. Only the parent
# controls S3, the boot disk mount and the reboot after a successful install.
work=/run/ec2-install-boot

# stopping: the machine goes down, because a script or the operator rebooted it.
stopping() { [ "$(systemctl is-system-running)" = stopping ]; }

# self show at the start of an install request. assert_install_request_unchanged and completion rechecks refresh $state.
memory_install_request_state=
# Same text as failClosedAfterInstallChange in self_request.go (section 9 seam).
EIB_INSTALL_REQUEST_CHANGED_PROBLEM='the install request changed while settings were read'

memory_bind_install_request_state() {
  disk_install_requested disk1 || disk_install_requested disk2 || return 0
  memory_install_request_state=$state
}

# Parent-only reset in main(). Survives subshells, built-in child, and unpack pipelines.
memory_reset_install_cancel_observed() {
  rm -f "$work/install-cancel-observed"
}

memory_mark_install_cancel_observed() {
  : >"$work/install-cancel-observed"
}

memory_install_cancel_observed() {
  [ -f "$work/install-cancel-observed" ]
}

# True when exit should not publish stays: superseded install or section 9 fail-closed PROBLEM at boot.
memory_suppress_exit_stays() {
  [ "$(value PROBLEM)" = "$EIB_INSTALL_REQUEST_CHANGED_PROBLEM" ] && return 0
  memory_install_request_superseded_at_exit
}

# True when the install snapshot at boot is stale: S3 moved to hold, another boot, or a new request.
memory_install_request_superseded_at_exit() {
  memory_install_cancel_observed && return 0
  local snap=${memory_install_request_state:-}
  [ -n "$snap" ] || return 1
  local original_at original_owner
  state=$snap
  original_owner=$(current_owner) || return 0
  original_at=$(value REQUEST_AT)
  state=$(ec2-install-boot self show) || { state=; return 1; }
  [ "$(current_owner)" = "$original_owner" ] || return 0
  if [ "${EIB_HANDOVER_FAILED:-}" = yes ] &&
     [ "$(value REQUEST_AT)" = absent ] &&
     [ "$(value HOLD)" = no ] &&
     [ -z "$(value PROBLEM)" ] &&
     [ "$(value BOOT)" = disk0 ] &&
     [ "$(value DISK1_INSTALL)" != yes ] &&
     [ "$(value DISK2_INSTALL)" != yes ] &&
     [ -z "$(value NEXTBOOT)" ]; then
    return 1
  fi
  if [ "$(value HOLD)" = yes ] ||
     [ "$(value BOOT)" != disk0 ] ||
     [ "$(value REQUEST_AT)" != "$original_at" ] ||
     [ "$(value PROBLEM)" = "$EIB_INSTALL_REQUEST_CHANGED_PROBLEM" ]; then
    return 0
  fi
  return 1
}

on_exit() {
  # The exit check refreshes the state used for status, or clears it on failure.
  local rc=$? state=${state:-}
  if [ "$memory_disk0_mounted" = yes ]; then
    umount -q "$root" 2>/dev/null || true
  fi
  if [ "$rc" != 75 ] && ! stopping; then
    if ! memory_suppress_exit_stays; then
      [ "$rc" = 0 ] || say "FAILED, staying in the memory OS. The reason is above."
      memory_status stays
    fi
  fi
  if [ "$rc" = 75 ] && [ "$memory_disk0_mounted" = yes ] && [ ! -f "$work/runs-retry-published" ]; then
    if ! memory_suppress_exit_stays; then
      memory_ensure_runs_since
      memory_export_runs_since
      boot_status runs disk0 "$work/runs-retry-published"
      unset EIB_RUNS_SINCE
    fi
  fi
  if [ "$memory_disk0_mounted" = yes ]; then
    umount "$disk0" || say "cannot unmount disk 0"
  fi
}

# fetch <dir> <list>: get the scripts that the list names from S3 into the empty dir.
fetch() {
  local name
  rm -rf "$1" && mkdir "$1" || return 1
  for name in ${2//,/ }; do
    # "|| return" and not errexit, which is off when the caller has "||".
    ec2-install-boot self get "scripts/$name" > "$1/$name" && chmod 755 "$1/$name" || return
  done
}

# unpack <image> <what> <prepare> <dir> [file]...: the files of the image, or only the files named, into dir.
# Nothing passes through RAM or /tmp: the stream goes from the registry to tar to the disk. The command
# prepare runs when the first bytes are here. A registry that sends none leaves the disk as it is.
unpack() {
  local image=$1 what=$2 prepare=$3 dir=$4 status
  shift 4
  # errexit is off in the braces, because of the "&&" after them.
  ec2-install-boot export "$image" | {
    dd bs=512 count=1 iflag=fullblock of=$work/first status=none && [ -s $work/first ] && $prepare &&
      cat $work/first - | tar -x -p --numeric-owner --xattrs --xattrs-include='*' -C "$dir" "$@"
  } && return
  status=("${PIPESTATUS[@]}")
  local i
  for i in "${!status[@]}"; do
    [ "${status[$i]}" = 75 ] && exit 75
  done
  # The status of export, when the registry cannot be reached, wins over that of tar.
  [ "${status[0]}" = 0 ] || exit "${status[0]}"
  if [ "$(stat -f -c %a "$dir")" = 0 ] || [ "$(stat -f -c %d "$dir")" = 0 ]; then
    die "$what is too small for $image: $(df -h --output=size "$dir" | tail -n 1 | tr -d ' ') is full"
  fi
  die "cannot unpack $image onto $what"
}

# format <disk> <label>: wipe the disk and mount a new filesystem on $root.
# The two ext4 features are left out so that older target systems can check and mount the disk.
format() {
  wipefs -qa "$1" && mkfs.ext4 -qF -L "$2" -O ^orphan_file,^metadata_csum_seed "$1" &&
    mkdir -p $root && mount "$1" $root
}

# Runs in the unpack pipeline after the first stage 2 bytes arrive, before wipefs.
prepare_os_format() {
  assert_install_request_unchanged "disk$1" yes
  format "$2" "$3"
}

install_os() {  # install_os <image> <disk> <transition> <label> <disk_n> <stage2_d> <pull> <installation>
  # pull is the same image by its digest. installation is the file with the identity of this install.
  local image=$1 disk=$2 transition=$3 label=$4 disk_n=$5 stage2_d=$6 pull=$7 installation=$8 data fs_type
  say "installing $image on $disk (disk $disk_n)"
  unpack "$pull" "disk $disk_n ($disk)" "prepare_os_format $disk_n $disk $label" $root
  check_init "$image"
  if [ "$transition" = kexec ] && ! find_kernel > /dev/null; then
    die "$image cannot be booted by kexec: /boot has no vmlinuz-<version> with an initrd of the same version"
  fi

  # What an OCI image lacks. Docker leaves hosts and resolv.conf empty. An empty resolv.conf stops
  # systemd-resolved and NetworkManager from making their own. An empty machine-id is filled at boot.
  mkdir -p $root/{dev,etc,proc,run,sys,tmp}
  # An image may end fstab with a comment and no newline.
  grep -qsE "^[[:blank:]]*LABEL=$label[[:blank:]]+/[[:blank:]]" "$root/etc/fstab" ||
    printf '\nLABEL=%s / ext4 defaults 0 1\n' "$label" >> "$root/etc/fstab"
  # A filesystem labelled PERSISTENT is mounted on /data. It is never formatted or changed here.
  if data=$(blkid -L PERSISTENT); then
    if ! grep -qE '^[[:blank:]]*LABEL=PERSISTENT[[:blank:]]+/data[[:blank:]]' "$root/etc/fstab"; then
      if ! fs_type=$(blkid -o value -s TYPE "$data") || [ -z "$fs_type" ]; then
        die "cannot read the filesystem type of PERSISTENT on $data for /data"
      fi
      printf '\nLABEL=PERSISTENT /data %s defaults,nofail 0 2\n' "$fs_type" >> "$root/etc/fstab"
    fi
    mkdir -p $root/data
    say "the filesystem labelled PERSISTENT on $data will be mounted on /data"
  fi
  value INSTANCE_ID > $root/etc/hostname
  [ -s $root/etc/hosts ] || echo '127.0.0.1 localhost' > $root/etc/hosts
  [ -L $root/etc/resolv.conf ] || [ -s $root/etc/resolv.conf ] || rm -f $root/etc/resolv.conf
  : > $root/etc/machine-id
  # The directory holds the scripts of STAGE2_SCRIPTS and nothing else. Only the files: the image runs them.
  rm -rf $root/etc/ec2-install-boot/stage2.d
  mkdir -p $root/etc/ec2-install-boot
  cp -r "$stage2_d" $root/etc/ec2-install-boot/stage2.d
  # The running OS shows this identity to instance verify. An image can bring an old file or a link.
  rm -rf $root/etc/ec2-install-boot.json
  install -m 644 "$installation" $root/etc/ec2-install-boot.json || die "cannot write the identity of the install"
  sync -f $root
  # Stage 1 requires the installed image name on the selected OS volume.
  echo "$image" > $root/etc/ec2-install-boot.installed
  sync -f $root
  umount $root
  say "installed $image on $disk (disk $disk_n)"
}

# Set before return when memory_action chose a GRUB target and the caller should reboot.
memory_reboot_target=
# yes after memory_mount_disk0, so the caller can unmount disk 0 on EXIT.
memory_disk0_mounted=no

memory_mount_disk0() {
  [ "$memory_disk0_mounted" = yes ] && return 0
  mkdir -p "$disk0" && mount LABEL=BOOT_CTRL "$disk0" || die "cannot mount disk 0"
  memory_disk0_mounted=yes
}

# The install phase clock for workflow watch (sections 7, 8, 11). Go reads EIB_RUNS_SINCE on runs only.
memory_ensure_runs_since() {
  [ -f "$work/runs-since" ] || date -u +%Y-%m-%dT%H:%M:%SZ >"$work/runs-since"
}

memory_export_runs_since() {
  local since
  if [ -f "$work/disk2-since" ]; then
    since=$(<"$work/disk2-since")
  elif [ -f "$work/runs-since" ]; then
    since=$(<"$work/runs-since")
  else
    return 0
  fi
  export EIB_RUNS_SINCE=$since
}

# Dual install only: start the disk 2 phase clock once when disk 1 has finished, before completion runs.
memory_begin_disk2_phase() {
  disk_install_requested disk2 || return 0
  [ -f "$work/runs-since" ] || return 0
  [ -f "$work/disk2-since" ] && return 0
  date -u +%Y-%m-%dT%H:%M:%SZ >"$work/disk2-since"
}

# Required runs publish before disk 2 install cleanup. Returns 1 when S3 rejects the write.
memory_publish_runs_flag() {
  local flag=$1
  [ "$memory_disk0_mounted" = yes ] || die "disk 0 is not mounted for a runs publish"
  memory_ensure_runs_since
  memory_export_runs_since
  if boot_status_write runs disk0 "$flag"; then
    unset EIB_RUNS_SINCE
    return 0
  fi
  unset EIB_RUNS_SINCE
  return 1
}

memory_status() {
  local word=$1 force=${2:-}
  if [ "$memory_disk0_mounted" = yes ] && current_owner >/dev/null; then
    if [ "$word" = runs ] && [ -z "$force" ] && [ -f "$work/runs-published" ]; then
      return 0
    fi
    local flag=
    if [ "$word" = runs ] && [ -z "$force" ]; then
      flag=$work/runs-published
    fi
    if [ "$word" = runs ]; then
      memory_ensure_runs_since
      memory_export_runs_since
    else
      unset EIB_RUNS_SINCE
    fi
    boot_status "$word" disk0 "$flag"
    unset EIB_RUNS_SINCE
  else
    # Without a verified look at disk 0, keep the last images as evidence only.
    ec2-install-boot self status "$word" ||
      say "cannot write the status to S3, going on"
  fi
}

# point_grub after kernel options are updated. Sets memory_reboot_target.
memory_select_grub() {
  local target=$1 broken opts
  [[ $target = disk1 || $target = disk2 ]] || die "memory_select_grub takes disk1 or disk2"
  complete_os "$target" || die "$target has no complete OS"
  broken=$(disk_setting "$target" BROKEN)
  if [ -z "$broken" ]; then
    opts=$(disk_setting "$target" KERNEL_OPTIONS)
    write_kernel_options "$target" "$opts"
  else
    say "keeping the kernel options on disk 0 for $target: $broken"
  fi
  point_grub "$target" || die "cannot point GRUB at $target"
  memory_reboot_target=$target
}

# The caller reports stays on exit, after the reason has reached the journal.
memory_action() {
  local boot next note problem
  memory_reboot_target=
  problem=$(value PROBLEM)
  if [ "$(value HOLD)" = yes ]; then
    [ -z "$problem" ] || say "$problem"
    say "hold is in S3: staying in the memory OS without touching any disk"
    return 0
  fi
  if [ "$problem" = "$EIB_INSTALL_REQUEST_CHANGED_PROBLEM" ]; then
    say "$problem: stopping without touching disks"
    return 0
  fi
  # A launch can precede enrollment. Only an assigned guest may report work.
  current_owner >/dev/null || die "refusing the request: ${problem:-missing membership}"
  memory_mount_disk0
  memory_status runs

  if [ -f "$disk0/note" ]; then
    note=$(< "$disk0/note")
    rm -f "$disk0/note"
    say "stage 1 could not start its OS: ${note:-no reason given}. Staying in the memory OS once"
    return 0
  fi
  [ -z "$problem" ] || die "refusing the request: $problem"

  boot=$(value BOOT)
  case $boot in
    disk1|disk2) memory_select_grub "$boot"; return ;;
    disk0) ;;
    *) die "unknown boot target $boot" ;;
  esac
  if disk_install_requested disk1 || disk_install_requested disk2; then
    memory_bind_install_request_state
    preflight_installs
    run_installs
    next=$(value NEXTBOOT)
    if [ -n "$next" ]; then
      memory_select_grub "$next"
      return
    fi
    say "the install is done: staying in the memory OS"
  else
    say "nothing to do in S3: staying in the memory OS"
  fi
}

main() {
  # shellcheck source=/dev/null
  . "$lib/boot-disk.sh"
  # shellcheck source=/dev/null
  . "$lib/disks.sh"
  # shellcheck source=/dev/null
  . "$lib/install-disk.sh"
  if [ "${1:-}" = --built-in ]; then
    trap 'umount -q "$root" 2>/dev/null || true' EXIT
    run_script_builtin
    return
  fi

  trap on_exit EXIT
  mkdir -p "$work"
  memory_reset_install_cancel_observed
  state=$(ec2-install-boot self show)
  memory_action
  if [ -n "$memory_reboot_target" ]; then
    umount "$disk0"
    memory_disk0_mounted=no
    say "rebooting into stage 1 of $memory_reboot_target"
    systemctl reboot
    trap - EXIT
  fi
}
