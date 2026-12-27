# Stage 1, sourced by boot.sh: a small memory OS of the target system, with the kernel of stage 2.
# shellcheck source=/dev/null
. "$lib/boot-disk.sh"
# GRUB boots it while /stage0.true is missing on disk 0. It reads S3 and does one of two things:
#   hold                  hand over to stage 0
#   else local            boot stage 2. install is left in S3
#   else install          hand over to stage 0
#   else                  boot stage 2
# To hand over, it creates /stage0.true on disk 0 and reboots. Whatever it cannot do itself, such
# as booting a disk 1 without an OS, also hands over, with the reason in the flag: stage 0 then
# stays once and says why. Stage 2 is booted by switch root, or by kexec with TRANSITION=kexec.

give_up() {
  hand_over ""
}

stage1_disk0_mounted=no

stage1_mount_disk0() {
  [ "$stage1_disk0_mounted" = yes ] && return 0
  mkdir -p "$disk0" && mount LABEL=BOOT_CTRL "$disk0" || die "cannot mount disk 0"
  stage1_disk0_mounted=yes
}

stage1_umount_disk0() {
  [ "$stage1_disk0_mounted" = yes ] || return 0
  umount "$disk0" || die "cannot unmount disk 0"
  stage1_disk0_mounted=no
}

# stage1_my_disk <cmdline>: disk1 or disk2 from a whole-word eib.disk=1|2 token, no eval.
stage1_my_disk() {
  local word n=
  local -a words
  read -r -a words <<< "$1"
  for word in "${words[@]}"; do
    case $word in
      eib.disk=[12])
        [ -z "$n" ] || die "the kernel command line has more than one eib.disk="
        n=${word#eib.disk=} ;;
    esac
  done
  [ -n "$n" ] || die "the kernel command line has no eib.disk=1 or eib.disk=2"
  printf 'disk%s' "$n"
}

stage1_reboot() {
  trap - EXIT
  stage1_umount_disk0
  systemctl reboot
  exit 0
}

# Recovery must work even if there is no room to save the reason for it.
stage1_handover() {
  local why=$1
  trap - EXIT
  umount -q "$root" 2> /dev/null || true
  stage1_mount_disk0
  point_grub disk0
  if [ -n "$why" ]; then
    printf '%s\n' "$why" > "$disk0/note" || say "cannot write the note on disk 0"
  fi
  say "handing over to stage 0${why:+ because $why}: rebooting"
  stage1_reboot
}

# Stage 1 uses only the boot markers from self show. A hold always wins.
stage1_action() {
  local boot problem my
  if [ "$(value HOLD)" = yes ]; then
    say "hold is in S3"
    stage1_handover ""
  fi
  problem=$(value PROBLEM)
  if [ -n "$problem" ]; then
    say "refusing the request: $problem"
    stage1_handover ""
  fi
  boot=$(value BOOT)
  case $boot in
    disk0|"") stage1_handover "" ;;
    disk1|disk2) ;;
    *) die "unknown boot target $boot" ;;
  esac
  my=$(stage1_my_disk "$1") || die "cannot identify the OS disk from the kernel command line"
  stage1_mount_disk0
  if [ "$boot" != "$my" ]; then
    if ! complete_os "$boot"; then
      say "$boot has no complete OS on disk 0"
      stage1_handover ""
    fi
    point_grub "$boot" || die "cannot point GRUB at $boot"
    say "S3 asks for $boot: rebooting so GRUB starts stage 1 of $boot"
    stage1_reboot
  fi
  complete_os "$my" || stage1_handover "$my has no complete OS on disk 0"
  start_os "$my"
}

# Any other failure hands over with the last thing said as the reason.
on_exit() {
  local rc=$?
  [ $rc = 0 ] || [ $rc = 75 ] || hand_over "${reason:-the stage 1 script failed with status $rc}"
}
die() {
  reason="$*"
  say "$reason"
  exit 1
}

# hand_over <reason>: create /stage0.true on disk 0, with the reason stage 1 could not boot stage 2
# if there is one, and reboot. disk 0 is unmounted before the reboot, so the flag is on the disk
# when GRUB reads it.
hand_over() {
  trap - EXIT
  umount -q $root 2> /dev/null || true
  mkdir -p $disk0
  if mount LABEL=BOOT_CTRL $disk0 && printf '%s' "$1" > $disk0/stage0.true && umount $disk0; then
    say "handing over to stage 0${1:+ because $1}: rebooting"
    systemctl reboot
  else
    say "cannot create /stage0.true on disk 0: staying in stage 1"
  fi
  exit 0
}

# add_modules: when stage 2 has no modules for the kernel of stage 1, they are copied to disk 1,
# so that it can load drivers. For a stage 2 with the same kernel as stage 1 this does nothing.
# The copy gets its name only when it is complete.
add_modules() {
  local version dir
  version=$(uname -r)
  dir=$root$(in_root /lib/modules)
  [ ! -d "$dir/$version" ] || return 0
  mount -o remount,rw $root
  mkdir -p "$dir"
  rm -rf "$dir/.$version.part"
  cp -a "/lib/modules/$version" "$dir/.$version.part"
  mv "$dir/.$version.part" "$dir/$version"
  mount -o remount,ro $root
  say "copied the modules of the kernel $version to disk 1"
}

# switch_root: disk 1 is mounted on $root. PID 1 switches root only in an initrd. slim.sh put
# /etc/initrd-release in the image, a copy of os-release, so PID 1 saw it at startup and drops
# stage 1 from RAM after the switch. ec2-install-boot-switch-root.target stops stage 1 and switches.
switch_root() {
  # Disk 1 stays mounted: it becomes /. A failure of the switch hands over to stage 0.
  systemctl --no-block isolate ec2-install-boot-switch-root.target ||
    die "systemd refused the switch root"
  trap - EXIT
}

boot_stage2() {  # boot_stage2 <why>
  local disk kernel initrd transition
  transition=$(value TRANSITION)
  udevadm settle
  disk=$(blkid -L TARGET_ROOT) || die "disk 1 has no OS: no disk has the label TARGET_ROOT"
  mkdir -p $root
  # Read-only: stage 2 checks its root filesystem and mounts it read-write, as at any boot.
  mount -o ro "$disk" $root
  [ -e $root/etc/ec2-install-boot.installed ] || die "disk 1 has no complete install: $disk has no /etc/ec2-install-boot.installed"
  check_init "the OS on disk 1"
  say "$1: booting stage 2, $(cat $root/etc/ec2-install-boot.installed), by $transition"
  if [ "$transition" = kexec ]; then
    read -r kernel initrd < <(find_kernel) ||
      die "stage 2 cannot be booted by kexec: /boot has no vmlinuz-<version> with an initrd of the same version"
    kexec -l "$kernel" --initrd="$initrd" \
      --command-line="root=LABEL=TARGET_ROOT ro console=ttyS0 selinux=0 systemd.tty.term.console=dumb"
    umount $root
    systemctl kexec || die "systemd refused kexec"
    trap - EXIT
    return
  fi
  add_modules
  switch_root
}

main() {
  trap on_exit EXIT
  state=$(ec2-install-boot self show)
  if [ "$(value HOLD)" = yes ]; then
    say "hold is in S3"
    hand_over ""
  elif [ "$(value LOCAL)" = yes ] && [ "$(value INSTALL)" = yes ]; then
    boot_stage2 "local is in S3, install is left there"
  elif [ "$(value LOCAL)" = yes ]; then
    boot_stage2 "local is in S3"
  elif [ "$(value INSTALL)" = yes ]; then
    say "install is in S3"
    hand_over ""
  else
    boot_stage2 "nothing is pending in S3"
  fi
}
