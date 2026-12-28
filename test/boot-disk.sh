#!/bin/bash
# Unit tests for boot-disk.sh on a temporary fake disk 0 mount. No QEMU, no real disks.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
boot_disk_sh=$repo/rootfs/usr/local/lib/ec2-install-boot/boot-disk.sh
disk0=$(mktemp -d)
value() { sed -n "s/^$1=//p" <<< "$state"; }
state=$'INSTANCE_ID=i-test\nROLE_ID=role-7b382c'
pass=0
failures=0

cleanup() { chmod -R u+rwx "$disk0"; rm -rf "$disk0"; }
trap cleanup EXIT

die() { echo "die: $*" >&2; exit 1; }

# shellcheck source=/dev/null
. "$boot_disk_sh"

. "$repo/test/disk-assertions.sh"

has_marker() { [ -e "$disk0/$1" ]; }

assert_markers() {
  local name=$1 want1=$2 want2=$3
  local g1=0 g2=0
  has_marker grub-disk1 && g1=1
  has_marker grub-disk2 && g2=1
  if [ "$g1" = "$want1" ] && [ "$g2" = "$want2" ]; then
    echo "PASS: $name"
    pass=$((pass + 1))
  else
    echo "FAIL: $name expected grub-disk1=$want1 grub-disk2=$want2 got $g1 $g2"
    failures=$((failures + 1))
  fi
}

fill_complete() {
  local d=$disk0/$1
  mkdir -p "$d"
  printf '%s\n' "$state" > "$d/owner"
  printf img > "$d/image"
  printf vmlinuz > "$d/stage1-vmlinuz"
  printf initrd > "$d/stage1-initrd.img"
}

reset_disk0() {
  rm -rf "$disk0"/*
  mkdir -p "$disk0"
}

# complete_os
reset_disk0
fill_complete disk1
expect_rc complete_disk1 0 complete_os disk1
expect_rc complete_disk2_missing 1 complete_os disk2
expect_rc complete_disk1_bad_arg 1 complete_os disk0

status_images() {
  local first second
  boot_disk_status_images first second
  printf '%s|%s' "$first" "$second"
}
fill_complete disk2
printf 'INSTANCE_ID=i-test\nROLE_ID=role-8f291a\n' > "$disk0/disk2/owner"
expect_out ignore_old_role 'img|' status_images
expect_rc refuse_old_role 1 point_grub disk2
state=${state/role-7b382c/role-8f291a}
expect_out reload_assignment '|img' status_images
state=${state/i-test/i-other}
expect_rc refuse_other_instance 1 complete_os disk2
expect_out other_instance_empty '|' status_images
state=INSTANCE_ID=i-test
expect_rc refuse_missing_role 1 complete_os disk1
unset state
expect_out emergency_without_state '|' status_images
expect_rc recover_without_state 0 point_grub disk0
state=$'INSTANCE_ID=i-test\nROLE_ID=role-7b382c'
echo extra >> "$disk0/disk1/owner"
expect_rc refuse_extra_evidence 1 complete_os disk1
rm "$disk0/disk1/owner"
expect_rc refuse_missing_owner 1 complete_os disk1

reset_disk0
mkdir -p "$disk0/disk1"
: > "$disk0/disk1/image"
printf x > "$disk0/disk1/stage1-vmlinuz"
printf y > "$disk0/disk1/stage1-initrd.img"
expect_rc incomplete_empty_image 1 complete_os disk1

reset_disk0
fill_complete disk1
rm "$disk0/disk1/stage1-vmlinuz"
expect_rc no_kernel 1 point_grub disk1
fill_complete disk1
rm "$disk0/disk1/stage1-initrd.img"
expect_rc no_initrd 1 point_grub disk1
assert_markers no_marker_for_partial_install 0 0

reset_disk0
fill_complete disk1
if [ "$EUID" != 0 ]; then
  chmod 000 "$disk0/disk1/image"
  expect_die unreadable_image "cannot read" complete_os disk1
  chmod 644 "$disk0/disk1/image"
fi

# point_grub disk1 and disk2
reset_disk0
fill_complete disk1
point_grub disk1
assert_markers point_grub_disk1 1 0

reset_disk0
fill_complete disk2
point_grub disk2
assert_markers point_grub_disk2 0 1

reset_disk0
fill_complete disk1
fill_complete disk2
touch "$disk0/grub-disk2"
point_grub disk1
assert_markers switch_to_disk1 1 0

reset_disk0
fill_complete disk1
fill_complete disk2
touch "$disk0/grub-disk1"
point_grub disk2
assert_markers switch_to_disk2 0 1

reset_disk0
touch "$disk0/grub-disk1"
touch "$disk0/grub-disk2"
point_grub disk0
assert_markers point_grub_disk0 0 0

# refuse without changing markers
reset_disk0
touch "$disk0/grub-disk1"
expect_rc refuse_incomplete_disk2 1 point_grub disk2
assert_markers refuse_incomplete_disk2 1 0

reset_disk0
touch "$disk0/grub-disk2"
expect_rc refuse_incomplete_disk1 1 point_grub disk1
assert_markers refuse_incomplete_disk1 0 1

reset_disk0
touch "$disk0/grub-disk1"
expect_rc refuse_invalid_target 1 point_grub disk9
assert_markers refuse_invalid_target 1 0

# unrelated files unchanged
reset_disk0
fill_complete disk1
echo keep > "$disk0/note"
echo stay > "$disk0/disk1/transition"
point_grub disk1
if grep -q keep "$disk0/note" && grep -q stay "$disk0/disk1/transition"; then
  echo "PASS: unrelated files unchanged"
  pass=$((pass + 1))
else
  echo "FAIL: unrelated files changed"
  failures=$((failures + 1))
fi

# point_grub filesystem error
reset_disk0
fill_complete disk1
mkdir "$disk0/grub-disk1"
expect_die cannot_make_marker "cannot update GRUB" point_grub disk1

# kernel options
reset_disk0
mkdir -p "$disk0/disk1"
write_kernel_options disk1 ''
expect_out empty_options '' read_kernel_options disk1
if grep -Fx 'set kernel_options=""' "$disk0/disk1/options.cfg"; then
  echo "PASS: empty kernel options file"
  pass=$((pass + 1))
else
  echo "FAIL: empty options file format"
  failures=$((failures + 1))
fi

reset_disk0
mkdir -p "$disk0/disk1"
write_kernel_options disk1 'isolcpus=2-7 nohz_full=2-7'
expect_out custom_options 'isolcpus=2-7 nohz_full=2-7' read_kernel_options disk1
if grep -Fx 'set kernel_options="isolcpus=2-7 nohz_full=2-7"' "$disk0/disk1/options.cfg"; then
  echo "PASS: custom kernel options file"
  pass=$((pass + 1))
else
  echo "FAIL: custom options file format"
  failures=$((failures + 1))
fi

mkdir -p "$disk0/disk2"
literal='quiet test=`touch '"$disk0"'/ran`'
write_kernel_options disk2 "$literal"
expect_out disk2_literal "$literal" read_kernel_options disk2
expect_out disk1_unchanged 'isolcpus=2-7 nohz_full=2-7' read_kernel_options disk1
expect_rc no_command_execution 1 test -e "$disk0/ran"

reset_disk0
mkdir -p "$disk0/disk1/options.cfg"
expect_die refuse_options_directory "cannot write" write_kernel_options disk1 foo

reset_disk0
mkdir -p "$disk0/disk1"
printf 'kernel_options="old"\n' > "$disk0/disk1/options.cfg"
expect_die read_invalid_options invalid read_kernel_options disk1

reset_disk0
mkdir -p "$disk0/disk1"
if [ "$EUID" != 0 ]; then
  chmod 555 "$disk0/disk1"
  expect_die write_options_readonly "cannot write" write_kernel_options disk1 foo
fi

say() { :; }
status_rc=0
ec2-install-boot() {
  [[ $1 = self && $2 = status ]] || die "unexpected ec2-install-boot $*"
  return "$status_rc"
}

reset_disk0
flag=$disk0/runs-published
status_rc=0
boot_status runs disk0 "$flag"
expect_rc status_flag_on_success 0 test -f "$flag"

reset_disk0
flag=$disk0/runs-published
status_rc=1
boot_status runs disk0 "$flag"
expect_rc status_flag_on_failure 1 test -e "$flag"

reset_disk0
flag=$disk0/runs-published
: >"$flag"
status_rc=1
expect_rc status_write_fails 1 boot_status_write runs disk0 "$flag"
expect_rc status_clears_stale_flag 1 test -e "$flag"

echo "boot-disk.sh: $pass passed, $failures failed"
[ "$failures" -eq 0 ]
