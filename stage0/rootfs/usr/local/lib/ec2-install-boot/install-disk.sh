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
  rm -f "$dir/image" "$dir/owner" && sync -f "$disk0" ||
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

# write_disk_stage1 <diskN> <stage1_image> <pull>: stage 1 payload for one OS disk on disk 0. pull is the
# same image by its digest.
write_disk_stage1() {
  local diskN=$1 image=$2 pull=$3 dir new
  check_install_disk "$diskN"
  dir=$disk0/$diskN
  new=$dir/stage1.new
  say "writing the stage 1 files of $image to $diskN on disk 0"
  rm -rf "$new" && mkdir "$new" || die "cannot prepare $new"
  unpack "$pull" "disk 0 ($diskN)" : "$new" stage1-vmlinuz stage1-initrd.img stage1.sha256 ||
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

# Tokens from the first install check in this run. Used after the OS is on disk
# so a completion retry does not depend on S3 markers that cleanup may have removed.
install_request_at=
install_nextboot=
install_completion_phase=

# Read self show into the named variable. After complete_os, exit 75 is retried here.
read_self_show_into() {
  local _out=$1 _buf rc
  while :; do
    _buf=$(ec2-install-boot self show) && printf -v "$_out" '%s' "$_buf" && return 0
    rc=$?
    if [ "$rc" = 75 ] && [ "${install_completion_phase:-}" = yes ]; then
      say "cannot read S3 for the install completion: trying again in 10 seconds"
      sleep 10
      continue
    fi
    return "$rc"
  done
}

# Completion can remove request markers, but the owner must stay the same.
refresh_completion_state() {
  local expected
  expected=$(current_owner) || die "missing or invalid INSTANCE_ID or ROLE_ID"
  read_self_show_into state || exit $?
  [ "$(current_owner)" = "$expected" ] || stop_install_on_supersession
}

assert_completion_request_unchanged() {
  refresh_completion_state
  [ -n "$(value REQUEST_AT)" ] || die "REQUEST_AT is empty in a fresh read"
  if [ "$(value REQUEST_AT)" != "$install_request_at" ] ||
    [ "$(value HOLD)" != no ] ||
    [ -n "$(value PROBLEM)" ] ||
    [ "$(value BOOT)" != disk0 ]; then
    stop_install_on_supersession
  fi
}

# Guarded self boot may clear boot/disk0 then exit 75. A retry sees REQUEST_AT=absent.
assert_completion_self_boot_unchanged() {
  local target=$1 retry_after_75=${2:-no}
  refresh_completion_state
  if [ "$retry_after_75" = yes ] && [ "$(value REQUEST_AT)" = absent ]; then
    if [ "$(value HOLD)" != no ] || [ -n "$(value PROBLEM)" ] ||
      [ "$(value DISK1_INSTALL)" = yes ] || [ "$(value DISK2_INSTALL)" = yes ] ||
      [ -n "$(value NEXTBOOT)" ]; then
      stop_install_on_supersession
    fi
    case $(value BOOT) in
      disk0 | "$target") return 0 ;;
      *) stop_install_on_supersession ;;
    esac
  fi
  [ -n "$(value REQUEST_AT)" ] || die "REQUEST_AT is empty in a fresh read"
  if [ "$(value REQUEST_AT)" != "$install_request_at" ] ||
    [ "$(value HOLD)" != no ] ||
    [ -n "$(value PROBLEM)" ] ||
    [ "$(value BOOT)" != disk0 ]; then
    stop_install_on_supersession
  fi
}

# Run one S3 step of install completion. Retries exit 75 without leaving the install loop.
completion_s3() {
  local state=$state rc
  while :; do
    assert_completion_request_unchanged
    "$@" && return 0
    rc=$?
    [ "$rc" = 75 ] || return "$rc"
    say "cannot reach S3 for the install completion: trying again in 10 seconds"
    sleep 10
  done
}

# Fetch a fresh self show and compare it to the settings checked at install start.
# diskN names the disk being installed. Expected install markers come from preflight
# state before the read. before_wipe=yes stops with a failure instead of exit 0.
stop_install_on_supersession() {
  memory_mark_install_cancel_observed
  if [ -n "${EIB_SCRIPT_BUILTIN:-}" ]; then
    die "a newer request is in S3: stopping the built-in install"
  fi
  say "a newer request is in S3: stopping the install"
  exit 0
}

stop_install_before_wipe() {
  memory_mark_install_cancel_observed
  die "a newer request is in S3: stopping before wipe"
}

assert_install_request_unchanged() {
  local diskN=$1 before_wipe=${2:-no} expected_at expected_nextboot expected_install want1 want2 got1 got2
  check_install_disk "$diskN"
  expected_install=$(disk_setting "$diskN" INSTALL_ID)
  local expected_owner
  expected_owner=$(current_owner) || die "missing or invalid INSTANCE_ID or ROLE_ID"
  expected_at=$(value REQUEST_AT)
  [ -n "$expected_at" ] || die "REQUEST_AT is missing"
  expected_nextboot=$(value NEXTBOOT)
  case $diskN in
    disk1)
      want1=yes
      disk_install_requested disk2 && want2=yes || want2=no
      ;;
    disk2)
      want1=no
      want2=yes
      ;;
  esac
  local state
  if [ "${install_completion_phase:-}" = yes ]; then
    read_self_show_into state || exit $?
  else
    state=$(ec2-install-boot self show) || exit $?
  fi
  [ -n "$(value REQUEST_AT)" ] || die "REQUEST_AT is empty in a fresh read"
  if [ "$(current_owner)" != "$expected_owner" ] ||
    [ "$(value REQUEST_AT)" != "$expected_at" ] ||
    [ "$(value HOLD)" != no ] ||
    [ -n "$(value PROBLEM)" ] ||
    [ "$(value BOOT)" != disk0 ] ||
    [ "$(value NEXTBOOT)" != "$expected_nextboot" ]; then
    if [ "$before_wipe" = yes ]; then
      stop_install_before_wipe
    else
      stop_install_on_supersession
    fi
  fi
  if [ "$(value DISK1_INSTALL)" = yes ]; then got1=yes; else got1=no; fi
  if [ "$(value DISK2_INSTALL)" = yes ]; then got2=yes; else got2=no; fi
  if [ "$got1" != "$want1" ] || [ "$got2" != "$want2" ]; then
    die "install markers in S3 are $got1 and $got2, expected $want1 and $want2"
  fi
  # Another tool can replace the install request alone. The new one is not what is on the disk.
  if [ "$(disk_setting "$diskN" INSTALL_ID)" != "$expected_install" ]; then
    if [ "$before_wipe" = yes ]; then
      stop_install_before_wipe
    else
      stop_install_on_supersession
    fi
  fi
}

# The record of the last completed install must be gone before the disk changes.
forget_installation() {
  local id
  id=$(value INSTANCE_ID)
  [ -n "$id" ] || die "INSTANCE_ID is missing"
  ec2-install-boot self delete "instances/$id/$1/installed.json" || exit $?
}

# record_installation <diskN>: the OS on the disk is complete, so S3 says which install it is. That stays true
# when a newer request is waiting, so only S3 that cannot be reached makes this wait.
record_installation() {
  local rc
  while :; do
    rc=0
    ec2-install-boot self installed "$1" "$work/$1/installation.json" || rc=$?
    [ "$rc" = 0 ] && break
    [ "$rc" = 75 ] || die "cannot record the install of $1 in S3"
    say "cannot reach S3 for the install record: trying again in 10 seconds"
    sleep 10
  done
  say "recorded installation $(disk_setting "$1" INSTALL_ID) for $1"
}

# When disk 0 shows a complete nextboot disk that is not being reinstalled, the
# OS volume must carry DISK$n. find_os_disk may pick a blank disk for a new
# install; that is not enough for an OS that already exists.
require_nextboot_os_volume() {
  local diskN=$1 n dev sig
  check_install_disk "$diskN"
  n=${diskN#disk}
  dev=$(find_os_disk "$n") || die "nextboot is $diskN but cannot find the disk for OS $n"
  sig=$(wipefs -n -i -O TYPE,LABEL "$dev") || die "cannot read the signatures of $dev"
  [[ $sig =~ ^[^[:space:]]+[[:blank:]]+DISK$n[[:blank:]]*$ ]] ||
    die "nextboot is $diskN but the volume with label DISK$n is missing"
}

# Retain the checked devices for the install loop. Nothing under disk 0 or on
# either OS disk changes until all requested disks have passed these checks.
declare -A install_device=()
preflight_installs() {
  local target next n broken s1 s2
  current_owner >/dev/null || die "missing or invalid INSTANCE_ID or ROLE_ID"
  install_device=()
  next=$(value NEXTBOOT)
  if [ -n "$next" ]; then
    check_install_disk "$next"
    if ! disk_install_requested "$next"; then
      if complete_os "$next"; then
        require_nextboot_os_volume "$next"
      else
        die "nextboot is $next but that disk has no complete OS and is not being installed"
      fi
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
    [ -n "$(disk_setting "$target" INSTALL_ID)" ] && [ -n "$(disk_setting "$target" STAGE1_PULL)" ] &&
      [ -n "$(disk_setting "$target" STAGE2_PULL)" ] || die "disk $n install has no installation ID or digests"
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
    ec2-install-boot lookup "$(disk_setting "$target" STAGE1_PULL)" "$(disk_setting "$target" STAGE2_PULL)" || exit $?
    mkdir -p "$work/$target" || die "cannot prepare $work/$target"
    ec2-install-boot self installation "$target" "$(disk_setting "$target" INSTALL_ID)" > "$work/$target/installation.json" ||
      exit $?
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
  current_owner > "$dir/owner.new" &&
    mv -fT "$dir/owner.new" "$dir/owner" || die "cannot write $dir/owner"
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
  assert_install_request_unchanged "$diskN"
  id=$(value INSTANCE_ID)
  [ -n "$id" ] || die "INSTANCE_ID is missing"
  # The first install of a pair leaves nextboot for the second one.
  if [ "$diskN" = disk1 ] && disk_install_requested disk2; then
    next=
  else
    next=$install_nextboot
  fi
  if [ -n "$next" ]; then
    check_install_disk "$next"
    completion_s3 ec2-install-boot self delete "instances/$id/$next/nextboot"
  fi
  completion_s3 ec2-install-boot self delete "instances/$id/$diskN/install"
  if [ -n "$next" ]; then
    completion_self_boot "$next"
  fi
}

completion_self_boot() {
  local target=$1 state=$state rc retry_after_75=no guard
  export EIB_HANDOVER_FAILED=yes
  while :; do
    assert_completion_self_boot_unchanged "$target" "$retry_after_75"
    if [ "$retry_after_75" = yes ] && [ "$(value REQUEST_AT)" = absent ]; then
      guard=absent
    else
      guard=$install_request_at
    fi
    rc=0
    EIB_SELF_BOOT_INSTALL_COMPLETE=$guard ec2-install-boot self boot "$target" || rc=$?
    if [ "$rc" = 0 ]; then
      unset EIB_HANDOVER_FAILED
      return 0
    fi
    [ "$rc" = 75 ] || return "$rc"
    retry_after_75=yes
    say "cannot reach S3 for the install completion: trying again in 10 seconds"
    sleep 10
  done
}

# A child of a custom script needs the same settings and device the parent checked.
write_install_context() {
  local target=$1
  printf '%s' "$state" > "$work/$target/request.state" &&
    printf '%s' "${install_device[$target]}" > "$work/$target/device" ||
    die "cannot save the checked settings for $target"
}

# boot.sh --built-in runs as a separate process. Only the parent changes S3.
run_script_builtin() {
  local target EIB_SCRIPT_BUILTIN=yes
  [[ ${EIB_DISK:-} = [12] ]] || die "EIB_DISK must be 1 or 2"
  target=disk$EIB_DISK
  [ -f "$work/active-disk" ] && [ "$(< "$work/active-disk")" = "$target" ] ||
    die "built-in install is not active for $target"
  state=$(< "$work/$target/request.state") || die "missing install state for $target"
  install_device[$target]=$(< "$work/$target/device") || die "missing install device for $target"
  [ "$(value HOLD)" = no ] || die "hold is in S3: nothing is installed"
  [ -z "$(value PROBLEM)" ] || die "there is $(value PROBLEM): nothing is installed"
  install_builtin "$target"
}

run_one_disk_install() {
  local target=$1 name rc list
  check_install_disk "$target"
  [ -n "${install_device[$target]:-}" ] || die "install on $target has no device from preflight"
  assert_install_request_unchanged "$target"
  memory_status runs
  forget_installation "$target"
  begin_install "$target"
  list=$(disk_setting "$target" STAGE0_SCRIPTS)
  if [ -z "$list" ]; then
    install_builtin "$target"
  else
    write_install_context "$target"
    for name in ${list//,/ }; do
      say "running scripts/$name for $target"
      # One active marker for both disks, only while the script runs.
      printf '%s' "$target" > "$work/active-disk" || die "cannot mark $target active"
      rc=0
      EIB_DISK=${target#disk} "$work/$target/stage0.d/$name" || rc=$?
      rm -f "$work/active-disk" || die "cannot clear the active disk"
      if stopping; then exit 0; fi
      if [ "$rc" != 0 ]; then
        [ "$rc" = 75 ] && exit 75
        die "scripts/$name for $target ended with status $rc"
      fi
      assert_install_request_unchanged "$target"
    done
  fi
  complete_os "$target" || die "install on $target did not finish: the completion marker is missing"
  install_completion_phase=yes
  record_installation "$target"
  # The next boot request is checked against the images in status. Publish
  # the completed image before S3 starts pointing at it, even on a first install.
  if [ "$target" = disk1 ] && disk_install_requested disk2; then
    publish_before_disk2_install
  else
    memory_status runs yes
  fi
  complete_install_request "$target"
  install_completion_phase=
}

# Dual install only: disk 2 phase clock and a stable runs header before disk 1 install is removed.
publish_before_disk2_install() {
  local attempt flag=$work/runs-published
  memory_begin_disk2_phase
  assert_install_request_unchanged disk1
  for attempt in 1 2; do
    if completion_s3 memory_publish_runs_flag "$flag"; then
      return 0
    fi
    if [ "$attempt" = 2 ]; then
      die "cannot publish status before disk 2 install"
    fi
    say "cannot write the status to S3, retrying once"
  done
}

# run_installs: disk 1, then disk 2. Stops on the first failure without touching later disks.
run_installs() {
  local target checked=
  for target in disk1 disk2; do
    disk_install_requested "$target" || continue
    if [ -z "$checked" ]; then
      [ -n "$(value REQUEST_AT)" ] || die "REQUEST_AT is missing"
      install_request_at=$(value REQUEST_AT)
      install_nextboot=$(value NEXTBOOT)
      [ "$(value HOLD)" = no ] || die "hold is in S3: nothing is installed"
      [ -z "$(value PROBLEM)" ] || die "there is $(value PROBLEM): nothing is installed"
      [ "$(value BOOT)" = disk0 ] || die "BOOT is $(value BOOT): expected disk0 for an install"
      checked=yes
    fi
    run_one_disk_install "$target"
  done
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
  assert_install_request_unchanged "$target"
  write_disk_stage1 "$target" "$stage1" "$(disk_setting "$target" STAGE1_PULL)"
  assert_install_request_unchanged "$target"
  install_os "$stage2" "$disk_dev" "$transition" "$label" "$n" "$work/$target/stage2.d" \
    "$(disk_setting "$target" STAGE2_PULL)" "$work/$target/installation.json"
  assert_install_request_unchanged "$target"
  finish_install "$target" "$stage2" "$transition" "$kernel_opts"
}
