#!/bin/bash
# Unit tests for stage1_action and stage1_handover. Temp disk 0 only; stubs, no devices or reboots.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
lib=$repo/rootfs/usr/local/lib/ec2-install-boot
stage1_sh=$repo/stage1/rootfs/usr/local/lib/ec2-install-boot/stage1.sh
disk0=/unused root=/unused/mnt/target
# shellcheck source=/dev/null
. "$stage1_sh"
. "$repo/test/disk-assertions.sh"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
disk0=$tmp/disk0
work=$tmp/work
mkdir -p "$disk0" "$work"
pass=0
failures=0
say() { echo "say: $*" >> "$work/log"; }
die() { say "$*"; exit 1; }
value() { sed -n "s/^$1=//p" <<< "$state"; }

# Exercise the real handover in a subshell. The fake reboot records the
# markers GRUB will see, and requires the boot disk to have been unmounted.
mount() {
  [ "$*" = "LABEL=BOOT_CTRL $disk0" ] || die "unexpected mount $*"
  echo mount >> "$work/mounts"
}

umount() {
  case $* in
    "$disk0") echo unmount >> "$work/mounts" ;;
    "-q $root") ;;
    *) die "unexpected umount $*" ;;
  esac
}

systemctl() {
  [ "$*" = reboot ] || die "unexpected systemctl $*"
  [ "$stage1_disk0_mounted" = no ] || die "reboot with disk 0 mounted"
  local selected=disk0
  if [ -e "$disk0/grub-disk1" ]; then selected=disk1; fi
  if [ -e "$disk0/grub-disk2" ]; then
    [ "$selected" = disk0 ] || die "both markers set"
    selected=disk2
  fi
  echo "$selected" >> "$work/reboot"
}

start_os() {
  [ "$stage1_disk0_mounted" = yes ] || die "disk 0 missing at start"
  echo "$1" >> "$work/start"
}

status_rc=0
ec2-install-boot() {
  if [[ $1 = self && $2 = status ]]; then
    shift 2
    printf '%s\n' "$*" >> "$work/status"
    return "$status_rc"
  fi
  die "unexpected ec2-install-boot $*"
}

fill_complete() {
  local diskN=$1 image=${2:-img}
  mkdir -p "$disk0/$diskN"
  printf '%s\n' $'INSTANCE_ID=i-test\nROLE_ID=role-7b382c' > "$disk0/$diskN/owner"
  printf '%s' "$image" > "$disk0/$diskN/image"
  printf v > "$disk0/$diskN/stage1-vmlinuz"
  printf i > "$disk0/$diskN/stage1-initrd.img"
}

reset_run() {
  stage1_disk0_mounted=no
  status_rc=0
  rm -rf "${disk0:?}"/* "${work:?}"/*
  : > "$disk0/grub-disk1"
  state=$(printf 'INSTANCE_ID=i-test\nROLE_ID=role-7b382c\nHOLD=%s\nPROBLEM=%s\nBOOT=%s\n' "${2:-no}" "${3:-}" "$1")
}

cmd1='rd.systemd.unit=multi-user.target eib.disk=1 console=ttyS0'
cmd2='eib.disk=2 console=ttyS0'

reset_run disk0
expect_out parse_disk1 disk1 stage1_my_disk "$cmd1"
expect_out parse_disk2 disk2 stage1_my_disk "$cmd2"
expect_rc bad_cmdline 1 stage1_my_disk 'console=ttyS0'
expect_rc embedded_token 1 stage1_my_disk 'x=eib.disk=1 eib.disk=20'
expect_rc duplicate_disk 1 stage1_my_disk 'eib.disk=1 eib.disk=2'

for cmd in "$cmd1" "$cmd2" 'no-disk'; do
  reset_run disk2 yes
  fill_complete disk2 web-v2
  (stage1_action "$cmd")
  expect_out hold_memory disk0 cat "$work/reboot"
  expect_rc hold_no_note 1 test -e "$disk0/note"
  expect_rc hold_no_start 1 test -e "$work/start"
done

reset_run disk1 no 'boot/disk9'
(stage1_action "$cmd1")
expect_out problem_memory disk0 cat "$work/reboot"
expect_rc problem_no_note 1 test -e "$disk0/note"

reset_run disk0
(stage1_action "$cmd1")
expect_out boot0_memory disk0 cat "$work/reboot"

reset_run disk2
fill_complete disk2 web-v2
(stage1_action "$cmd1")
expect_out other_complete disk2 cat "$work/reboot"
expect_rc other_no_start 1 test -e "$work/start"

reset_run disk2
(stage1_action "$cmd1")
expect_out other_incomplete disk0 cat "$work/reboot"
expect_rc other_no_note 1 test -e "$disk0/note"

for n in 1 2; do
  reset_run disk$n
  fill_complete disk$n web-v$n
  (stage1_action "eib.disk=$n")
  expect_out own_starts disk$n cat "$work/start"
  expect_rc own_no_reboot 1 test -e "$work/reboot"
done

reset_run disk1
(stage1_action "$cmd1")
expect_rc own_incomplete_text 0 grep -q 'no complete OS' "$disk0/note"
expect_rc own_no_start 1 test -e "$work/start"

reset_run disk1
fill_complete disk1 web-v1
state=${state/role-7b382c/role-8f291a}
(stage1_action "$cmd1")
expect_out wrong_role_memory disk0 cat "$work/reboot"
expect_rc wrong_role_no_start 1 test -e "$work/start"

reset_run disk9
expect_rc invalid_boot 1 stage1_action "$cmd1"

reset_run disk1
fill_complete disk1 web-v1
fill_complete disk2 web-v2
touch "$disk0/grub-disk2"
(stage1_handover 'switch root failed')
expect_out handover_note 'switch root failed' cat "$disk0/note"
expect_out handover_markers disk0 cat "$work/reboot"
expect_out handover_one_mount $'mount\nunmount' cat "$work/mounts"
expect_out handover_invalidates_starts 'runs disk0 web-v1 web-v2' tail -n1 "$work/status"

reset_run disk1
fill_complete disk1 web-v1
status_rc=1
(stage1_handover 'switch root failed')
expect_out handover_status_write_failed disk0 cat "$work/reboot"
expect_rc handover_status_error_logged 0 grep -q 'cannot write the status' "$work/log"

reset_run disk1
stage1_disk0_mounted=yes
(stage1_handover '')
expect_rc timeout_no_note 1 test -e "$disk0/note"
expect_rc timeout_no_status 1 test -e "$work/status"
expect_out timeout_memory disk0 cat "$work/reboot"
expect_out handover_does_not_remount unmount cat "$work/mounts"

reset_run disk2
fill_complete disk2 web-v2
mkdir "$disk0/note"
(stage1_handover 'switch failed') 2>/dev/null
expect_out note_write_failed disk0 cat "$work/reboot"
expect_rc note_error_logged 0 grep -q 'cannot write the note' "$work/log"
expect_out note_fail_still_invalidates 'runs disk0  web-v2' tail -n1 "$work/status"

echo "stage1-route.sh: $pass passed, $failures failed"
[ "$failures" = 0 ]
