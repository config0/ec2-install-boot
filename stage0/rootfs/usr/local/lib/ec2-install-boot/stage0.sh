# Stage 0, sourced by boot.sh: the memory OS that holds all the logic. GRUB boots it while
# /stage0.true exists on disk 0. It reads S3, in this order:
#   hold      stay, touch no disk, keep the flag
#   scripts   when STAGE0_SCRIPTS names some, they run in place of the rest, the built-in flow. A script can
#             call that with "boot.sh --built-in". If a script fails: stay
#   install   (and no local) write stage 1 to disk 0 and stage 2 to disk 1, delete install,
#             remove the flag, reboot into stage 1
#   else      disk 0 has stage 1: remove the flag and reboot into stage 1. Else stay.
# Every failure stays in stage 0, with the flag, and says why on the serial console and in
# instances/<id>/report in S3.

work=/run/ec2-install-boot  # files of this boot, in RAM

# report runs|stays|left: write the report, for "instance show". It never stops stage 0.
report() {
  ec2-install-boot self report "$1" || say "cannot write the report to S3, going on"
}

give_up() {
  say "rebooting. /stage0.true stays, so stage 0 runs again"
  systemctl reboot
}

# stopping: the machine goes down, because a script or the operator rebooted it.
stopping() { [ "$(systemctl is-system-running)" = stopping ]; }

# A run that ends with 75 leaves nothing mounted, so that the next run can mount again. Any other end
# means that stage 0 stays: leave takes this trap away before it reboots. After the built-in flow of a
# script, the run that started the script says how it goes on.
on_exit() {
  local rc=$?
  umount -q $root $disk0 2>/dev/null || true
  if [ $rc = 75 ] || [ -n "$built_in" ] || stopping; then return; fi
  [ $rc = 0 ] || say "FAILED, staying in stage 0. The reason is above."
  report stays
}

# leave <why>: remove the flag from disk 0, which is mounted, and reboot into stage 1. In the built-in flow
# of a script this only writes down why: run_scripts does it when the last script is done.
leave() {
  if [ -n "$built_in" ]; then
    echo "$1" > $work/leave
    say "$1. Stage 0 reboots into stage 1 when the last script is done"
    exit 0
  fi
  rm $disk0/stage0.true
  umount $disk0
  trap - EXIT
  say "$1: rebooting into stage 1"
  report left
  systemctl reboot
  exit 0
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

# run_scripts <list>: run these scripts as root, in the order of the list, which "self show" has sorted.
# All of them are here before the first one runs. Nothing runs after a script that reboots the machine.
run_scripts() {
  local name rc
  fetch $work/stage0.d "$1"
  rm -f $work/leave
  for name in ${1//,/ }; do
    say "running scripts/$name"
    report runs
    rc=0
    "$work/stage0.d/$name" || rc=$?
    if stopping; then exit 0; fi
    [ $rc = 0 ] || die "scripts/$name ended with status $rc"
  done
  if [ -e $work/leave ]; then
    mkdir -p $disk0
    mount LABEL=BOOT_CTRL $disk0
    leave "$(cat $work/leave)"
  fi
  say "the scripts are done: staying in stage 0"
  exit 0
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
  # The status of export, 75 when the registry cannot be reached, wins over that of tar.
  [ "${status[0]}" = 0 ] || exit "${status[0]}"
  if [ "$(stat -f -c %a "$dir")" = 0 ] || [ "$(stat -f -c %d "$dir")" = 0 ]; then
    die "$what is too small for $image: $(df -h --output=size "$dir" | tail -n 1 | tr -d ' ') is full"
  fi
  die "cannot unpack $image onto $what"
}

# ponytail: disk 1 is the NVMe disk besides disk 0 (label BOOT_CTRL) that has the label TARGET_ROOT.
# If no disk has it, disk 1 is a blank disk: no filesystem and no partition table on the whole disk.
# A disk with anything on it and without the label is never wiped. With more blank disks it is the
# one with the first EBS device name (sdb before sdc), which EBS keeps in the NVMe identify data.
# Instance store is skipped. Limit: two-letter names (xvdba) sort before xvdc.
find_disk1() {
  local boot others disk signatures labelled="" blank="" used="" name names=""
  udevadm settle
  boot=$(lsblk -npo PKNAME "$(blkid -L BOOT_CTRL)")
  [ -n "$boot" ] || die "cannot find the disk of the BOOT_CTRL partition"
  others=$(lsblk -dnpo NAME,TYPE,MODEL |
    awk -v boot="$boot" '$1 ~ /nvme/ && $2 == "disk" && $1 != boot && !/NVMe Instance Storage/ {print $1}')
  [ -n "$others" ] || die "there is no disk 1"
  for disk in $others; do
    # Read from the disk, not from udev: udev can miss the mkfs of a try that failed a moment ago.
    # A plain assignment, so that a failing wipefs stops the script instead of reading as blank.
    signatures=$(wipefs -n -i -O TYPE,LABEL "$disk")
    if awk '$2 == "TARGET_ROOT" {found = 1} END {exit !found}' <<< "$signatures"; then
      labelled+=" $disk"
    elif [ -z "$signatures" ]; then
      blank+=" $disk"
    else
      used+=" $disk"
    fi
  done
  if [ -n "$labelled" ]; then
    [ "$(wc -w <<< "$labelled")" = 1 ] || die "more than one disk has the label TARGET_ROOT:$labelled"
    echo "${labelled# }"
    return
  fi
  [ -n "$blank" ] || die "no disk to install on: ${used# } has data and not the label TARGET_ROOT." \
    "It is never wiped. To install on it, wipe it (wipefs -a) or give it the label TARGET_ROOT."
  if [ "$(wc -w <<< "$blank")" = 1 ]; then
    echo "${blank# }"
    return
  fi
  for disk in $blank; do
    nvme id-ctrl --raw-binary "$disk" > /run/nvme-id
    name=$(dd if=/run/nvme-id bs=1 skip=3072 count=32 status=none | tr -d ' \0' | sed -E 's|^/dev/||; s/^(sd|xvd)//')
    [ -n "$name" ] || die "cannot tell which disk is disk 1: $disk has no EBS device name"
    names+="$name $disk"$'\n'
  done
  sort <<< "${names%$'\n'}" | sed -n '1s/.* //p'
}

# write_stage1 <image>: the stage 1 kernel and initramfs go to disk 0 beside the old ones, are
# synced and checked against stage1.sha256 as read back from the disk, and only then renamed.
# stage1-vmlinuz is renamed last: stage 0 counts stage 1 as there when it exists. The flag stays
# set until both stages are installed, so a cut-off write leaves a disk 0 that boots stage 0.
write_stage1() {
  local new=$disk0/stage1.new
  say "writing the stage 1 files of $1 to disk 0"
  rm -rf $new
  mkdir $new
  unpack "$1" "disk 0" : $new stage1-vmlinuz stage1-initrd.img stage1.sha256
  sync -f $disk0
  echo 1 > /proc/sys/vm/drop_caches
  (cd $new && sha256sum --quiet -c stage1.sha256) || die "the stage 1 files of $1 on disk 0 do not match stage1.sha256"
  rm -f $disk0/stage1-vmlinuz
  mv $new/stage1-initrd.img $disk0/stage1-initrd.img
  mv $new/stage1-vmlinuz $disk0/stage1-vmlinuz
  rm -rf $new
  sync -f $disk0
  say "wrote the stage 1 files of $1 to disk 0:$(du -h $disk0/stage1-* | awk '{printf " %s %s", $2, $1}')"
}

# format <disk> <label>: wipe the disk and mount a new filesystem on $root.
# The two ext4 features are left out so that older target systems can check and mount the disk.
format() {
  wipefs -qa "$1" && mkfs.ext4 -qF -L "$2" -O ^orphan_file,^metadata_csum_seed "$1" &&
    mkdir -p $root && mount "$1" $root
}

install_os() {  # install_os <image> <disk> <transition> <label> <disk_n> <stage2_d>
  local image=$1 disk=$2 transition=$3 label=$4 disk_n=$5 stage2_d=$6 data
  say "installing $image on $disk (disk $disk_n)"
  unpack "$image" "disk $disk_n ($disk)" "format $disk $label" $root
  check_init "$image"
  if [ "$transition" = kexec ] && ! find_kernel > /dev/null; then
    die "$image cannot be booted by kexec: /boot has no vmlinuz-<version> with an initrd of the same version"
  fi

  # What an OCI image lacks. Docker leaves hosts and resolv.conf empty. An empty resolv.conf stops
  # systemd-resolved and NetworkManager from making their own. An empty machine-id is filled at boot.
  mkdir -p $root/{dev,etc,proc,run,sys,tmp}
  grep -qsE "^[[:blank:]]*LABEL=$label[[:blank:]]+/[[:blank:]]" $root/etc/fstab || echo "LABEL=$label / ext4 defaults 0 1" >> $root/etc/fstab
  # A filesystem labelled PERSISTENT is mounted on /data. It is never formatted or changed here.
  if data=$(blkid -L PERSISTENT); then
    grep -qs PERSISTENT $root/etc/fstab ||
      echo "LABEL=PERSISTENT /data $(blkid -o value -s TYPE "$data") defaults,nofail 0 2" >> $root/etc/fstab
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

memory_status() {
  local word=$1
  if [ "$memory_disk0_mounted" = yes ]; then
    boot_status "$word" disk0
  else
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
  if [ "$(value HOLD)" = yes ]; then
    say "hold is in S3: staying in the memory OS without touching any disk"
    return 0
  fi
  memory_mount_disk0
  memory_status runs

  if [ -f "$disk0/note" ]; then
    note=$(< "$disk0/note")
    rm -f "$disk0/note"
    say "stage 1 could not start its OS: ${note:-no reason given}. Staying in the memory OS once"
    return 0
  fi
  problem=$(value PROBLEM)
  [ -z "$problem" ] || die "refusing the request: $problem"

  boot=$(value BOOT)
  case $boot in
    disk1|disk2) memory_select_grub "$boot"; return ;;
    disk0) ;;
    *) die "unknown boot target $boot" ;;
  esac
  if disk_install_requested disk1 || disk_install_requested disk2; then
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

install() {
  local stage1_image stage2_image disk rc=0
  [ -z "$(value PROBLEM)" ] || die "install is in S3, but there is $(value PROBLEM). Nothing was written"
  stage1_image=$(value STAGE1_IMAGE) stage2_image=$(value STAGE2_IMAGE)
  # Everything that can say no comes before the first write, so that a mistake in a name or a full
  # pull limit leaves the machine with the system it has.
  say "looking up $stage1_image and $stage2_image"
  ec2-install-boot lookup "$stage1_image" "$stage2_image" && fetch $work/stage2.d "$(value STAGE2_SCRIPTS)" || rc=$?
  if [ $rc != 0 ]; then
    say "nothing was written"
    exit $rc
  fi
  disk=$(find_disk1)
  mkdir -p $disk0
  mount LABEL=BOOT_CTRL $disk0
  write_stage1 "$stage1_image"
  install_os "$stage2_image" "$disk" "$(value TRANSITION)" TARGET_ROOT 1 "$work/stage2.d"
  ec2-install-boot self delete "instances/$(value INSTANCE_ID)/install"
  say "deleted install in S3"
  leave "both stages are installed"
}

main() {  # main [--built-in]
  built_in=${1:-}
  trap on_exit EXIT
  mkdir -p $work
  state=$(ec2-install-boot self show)
  report runs

  # hold wins over everything else in S3, and no disk is touched: not even disk 0 is mounted.
  if [ "$(value HOLD)" = yes ]; then
    say "hold is in S3: staying in stage 0. No disk is touched, and every other file in S3 is left as it is"
    exit 0
  fi
  if [ -z "$built_in" ] && [ -n "$(value STAGE0_SCRIPTS)" ]; then
    run_scripts "$(value STAGE0_SCRIPTS)"
  fi
  if [ "$(value INSTALL)" = yes ] && [ "$(value LOCAL)" = no ]; then
    install
  fi

  local why="nothing is pending in S3"
  if [ "$(value LOCAL)" = yes ]; then why="local is in S3"; fi
  if [ "$(value INSTALL)" = yes ]; then why+=", install is left there and ignored"; fi
  mkdir -p $disk0
  mount LABEL=BOOT_CTRL $disk0
  if ! [ -e $disk0/stage1-vmlinuz ]; then
    umount $disk0
    say "$why, and disk 0 has no stage 1: staying in stage 0. Put install in S3 to install both stages"
    exit 0
  fi
  # Stage 1 writes into the flag why it could not boot stage 2. Stage 0 then stays once.
  local reason
  reason=$(cat $disk0/stage0.true)
  if [ -n "$reason" ]; then
    : > $disk0/stage0.true
    umount $disk0
    say "stage 1 could not boot stage 2: $reason"
    say "staying in stage 0. A reboot tries stage 1 again, and install in S3 installs both stages again"
    exit 0
  fi
  leave "$why"
}
