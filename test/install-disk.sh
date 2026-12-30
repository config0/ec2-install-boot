#!/bin/bash
# Unit tests for install-disk.sh on a temporary fake disk 0 mount. No QEMU, no real disks.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
boot_disk_sh=$repo/rootfs/usr/local/lib/ec2-install-boot/boot-disk.sh
install_disk_sh=$repo/stage0/rootfs/usr/local/lib/ec2-install-boot/install-disk.sh
disk0=$(mktemp -d)
value() { sed -n "s/^$1=//p" <<< "$state"; }
state=$'INSTANCE_ID=i-test\nROLE_ID=role-7b382c'
pass=0
failures=0

cleanup() {
  chmod -R u+rwx "$disk0" 2>/dev/null || true
  rm -rf "$disk0"
}
trap cleanup EXIT

say() { :; }
die() { echo "die: $*" >&2; exit 1; }

# shellcheck source=/dev/null
. "$boot_disk_sh"
# shellcheck source=/dev/null
. "$install_disk_sh"

. "$repo/test/disk-assertions.sh"
drop_disk_caches() { :; }

has_image() { [ -s "$disk0/$1/image" ]; }

reset_disk0() {
  rm -rf "$disk0"/*
  mkdir -p "$disk0/disk1" "$disk0/disk2"
}

stub_unpack_ok() {
  local image=$1 what=$2 prepare=$3 dir=$4
  shift 4
  $prepare
  printf 'vmlinuz-%s\n' "$image" > "$dir/stage1-vmlinuz"
  printf 'initrd-%s\n' "$image" > "$dir/stage1-initrd.img"
  (
    cd "$dir"
    sha256sum stage1-vmlinuz stage1-initrd.img > stage1.sha256
  )
}

fill_stage1() {
  local diskN=$1 image=$2
  unpack() { stub_unpack_ok "$@"; }
  write_disk_stage1 "$diskN" "$image" "$image"
  unset -f unpack
}

# begin_install
reset_disk0
mkdir -p "$disk0/disk1"
printf old > "$disk0/disk1/image"
printf old > "$disk0/disk1/owner"
begin_install disk1
expect_rc begin_removes_owner 1 test -e "$disk0/disk1/owner"
if has_image disk1; then
  echo "FAIL: begin_install did not drop image"
  failures=$((failures + 1))
else
  echo "PASS: begin_install drops image"
  pass=$((pass + 1))
fi
printf keep > "$disk0/disk1/stage1-vmlinuz"
begin_install disk1
if [ -s "$disk0/disk1/stage1-vmlinuz" ]; then
  echo "PASS: begin_install keeps stage 1 files"
  pass=$((pass + 1))
else
  echo "FAIL: begin_install removed stage 1 files"
  failures=$((failures + 1))
fi

expect_die begin_install_bad_disk unknown begin_install disk0

# write_disk_stage1 on both disks, isolated
reset_disk0
fill_stage1 disk1 img-a
fill_stage1 disk2 img-b
if [ "$(cat "$disk0/disk1/stage1-vmlinuz")" = "vmlinuz-img-a" ] &&
  [ "$(cat "$disk0/disk2/stage1-vmlinuz")" = "vmlinuz-img-b" ]; then
  echo "PASS: write_disk_stage1 both disks"
  pass=$((pass + 1))
else
  echo "FAIL: write_disk_stage1 disk isolation"
  failures=$((failures + 1))
fi
expect_rc no_image_after_stage1 1 complete_os disk1

reset_disk0
fill_complete() {
  begin_install "$1"
  fill_stage1 "$1" "$2"
  finish_install "$1" "$2" switchroot ''
}
fill_complete disk1 web-v1
if complete_os disk1 && [ "$(cat "$disk0/disk1/image")" = web-v1 ] &&
  [ "$(cat "$disk0/disk1/transition")" = switchroot ]; then
  echo "PASS: finish_install disk1 complete"
  pass=$((pass + 1))
else
  echo "FAIL: finish_install disk1 complete"
  failures=$((failures + 1))
fi

reset_disk0
fill_complete disk2 db-v2
if complete_os disk2 && grep -Fx 'set kernel_options=""' "$disk0/disk2/options.cfg"; then
  echo "PASS: finish_install disk2 complete"
  pass=$((pass + 1))
else
  echo "FAIL: finish_install disk2 complete"
  failures=$((failures + 1))
fi

reset_disk0
fill_stage1 disk1 img-a
finish_install disk1 web-v1 kexec 'isolcpus=2-7'
expect_out_kernel=$(read_kernel_options disk1)
if [ "$expect_out_kernel" = 'isolcpus=2-7' ]; then
  echo "PASS: finish_install kernel options"
  pass=$((pass + 1))
else
  echo "FAIL: finish_install kernel options got $expect_out_kernel"
  failures=$((failures + 1))
fi

# missing payload: failed unpack leaves no completion marker
reset_disk0
begin_install disk1
unpack() { return 1; }
expect_die unpack_fails "cannot unpack" write_disk_stage1 disk1 missing.img missing.img
unset -f unpack
if has_image disk1; then
  echo "FAIL: failed unpack left image"
  failures=$((failures + 1))
else
  echo "PASS: failed unpack no image"
  pass=$((pass + 1))
fi

# sha mismatch leaves no completion marker
reset_disk0
begin_install disk1
unpack() {
  local dir=$4
  shift 4
  printf bad > "$dir/stage1-vmlinuz"
  printf bad > "$dir/stage1-initrd.img"
  printf '0000000000000000000000000000000000000000000000000000000000000000  stage1-vmlinuz\n' > "$dir/stage1.sha256"
}
expect_die sha_mismatch stage1.sha256 write_disk_stage1 disk1 bad.img bad.img
unset -f unpack
expect_rc sha_no_complete 1 complete_os disk1

# finish without stage 1 must not publish image
reset_disk0
begin_install disk1
expect_die finish_without_stage1 "stage 1 files" finish_install disk1 web-v1 switchroot ''
if has_image disk1; then
  echo "FAIL: finish without stage 1 wrote image"
  failures=$((failures + 1))
else
  echo "PASS: finish without stage 1 no image"
  pass=$((pass + 1))
fi

reset_disk0
fill_stage1 disk1 img-a
mkdir "$disk0/disk1/owner"
expect_die owner_write_fails "cannot write" finish_install disk1 web-v1 switchroot ''
expect_rc no_image_without_owner 1 has_image disk1

# failed options write must not publish image
reset_disk0
fill_stage1 disk1 img-a
mkdir -p "$disk0/disk1/options.cfg"
expect_die options_write_fails "cannot write" finish_install disk1 web-v1 switchroot foo
if has_image disk1; then
  echo "FAIL: failed options write left image"
  failures=$((failures + 1))
else
  echo "PASS: failed options write no image"
  pass=$((pass + 1))
fi

# begin on one disk does not touch the other disk image
reset_disk0
mkdir -p "$disk0/disk1" "$disk0/disk2"
printf web > "$disk0/disk1/image"
printf db > "$disk0/disk2/image"
begin_install disk2
if [ "$(cat "$disk0/disk1/image")" = web ] && ! has_image disk2; then
  echo "PASS: begin_install isolates disks"
  pass=$((pass + 1))
else
  echo "FAIL: begin_install touched other disk"
  failures=$((failures + 1))
fi

# A failed replacement must disable just the target, even with old boot files present.
reset_disk0
fill_complete disk1 web-v1
fill_complete disk2 db-v2
begin_install disk2
mkdir "$disk0/disk2/transition.new"
expect_die transition_fails "cannot write" finish_install disk2 db-v3 kexec foo
expect_rc failed_replacement_incomplete 1 complete_os disk2
expect_rc other_disk_still_bootable 0 complete_os disk1

reset_disk0
fill_stage1 disk2 img-b
sync() { return 1; }
expect_die failed_sync_before_publish "cannot write" finish_install disk2 db-v3 switchroot ''
unset -f sync
expect_rc no_marker_after_failed_sync 1 has_image disk2

reset_disk0
mkdir "$disk0/disk1/image"
expect_die failed_invalidation "cannot clear" begin_install disk1

echo "install-disk.sh: $pass passed, $failures failed"
[ "$failures" -eq 0 ]
