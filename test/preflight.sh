#!/bin/bash
# Unit tests for preflight_installs. Temp fixtures only; no QEMU, no real AWS.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
boot_disk_sh=$repo/rootfs/usr/local/lib/ec2-install-boot/boot-disk.sh
install_disk_sh=$repo/stage0/rootfs/usr/local/lib/ec2-install-boot/install-disk.sh
disk0=$(mktemp -d)
lib=$repo/stage0/rootfs/usr/local/lib/ec2-install-boot
. "$lib/stage0.sh"
work=$(mktemp -d)
pass=0
failures=0

cleanup() {
  chmod -R u+rwx "$disk0" "$work" 2>/dev/null || true
  rm -rf "$disk0" "$work"
}
trap cleanup EXIT

say() { :; }
die() { echo "die: $*" >&2; exit 1; }

# Stub wipefs for require_nextboot_os_volume. Real installs use disks.sh.
wipefs() {
  local disk
  while [ $# -gt 0 ]; do
    case $1 in
      -n|-i|-O) shift ;;
      TYPE,LABEL) shift ;;
      *) disk=$1; shift ;;
    esac
  done
  case $disk in
    /dev/nvme1n1) printf 'ext4  DISK1\n' ;;
    /dev/nvme2n1)
      if [ -n "${disk2_volume_attached:-}" ]; then printf 'ext4  DISK2\n'; fi
      ;;
  esac
  return 0
}

value() { sed -n "s/^$1=//p" <<< "$state"; }

# shellcheck source=/dev/null
. "$boot_disk_sh"
# shellcheck source=/dev/null
. "$install_disk_sh"

. "$repo/test/disk-assertions.sh"

# Exercise the real fetch function. Stub only its CLI and the device finder.
ec2-install-boot() {
  case $1 in
    lookup)
      [ "$2" != "$fail_lookup" ] || return "$failure_code"
      ;;
    self)
      if [ "$2" = installation ]; then
        [ "$3 $4" != "$fail_installation" ] || return "$failure_code"
        echo "identity $3 $4"
        return
      fi
      [ "$2" = get ] || die "unexpected self command $*"
      [ "$3" != "$fail_get" ] || return "$failure_code"
      printf '#!/bin/bash\n# stub %s\n' "$3"
      ;;
    *) die "unexpected ec2-install-boot $*" ;;
  esac
}

snapshot_disk0() {
  cp -a "$disk0" "$work/before"
}

disk0_unchanged() {
  diff -r "$work/before" "$disk0"
}

reset_fixture() {
  fail_lookup=
  fail_get=
  fail_installation=
  failure_code=1
  disk2_volume_attached=yes
  rm -rf "${disk0:?}"/* "${work:?}"/*
  mkdir -p "$disk0/disk1" "$disk0/disk2"
  unset -f find_os_disk 2>/dev/null || true
  find_os_disk() {
    case $1 in
      1) echo /dev/nvme1n1 ;;
      2) echo /dev/nvme2n1 ;;
      *) die "bad find_os_disk $1" ;;
    esac
  }
}

fill_complete() {
  printf '%s\n' $'INSTANCE_ID=i-test\nROLE_ID=role-7b382c' > "$disk0/$1/owner"
  local diskN=$1 image=$2
  printf '%s\n' "$image" > "$disk0/$diskN/image"
  printf vmlinuz > "$disk0/$diskN/stage1-vmlinuz"
  printf initrd > "$disk0/$diskN/stage1-initrd.img"
}

base_state() {
  state=$'INSTANCE_ID=i-test\nROLE_ID=role-7b382c\nHOLD=no\nBOOT=disk0\nPROBLEM=\nNEXTBOOT=\n'
  state+=$'DISK1_INSTALL=no\nDISK1_BROKEN=\nDISK1_STAGE0_SCRIPTS=\nDISK1_STAGE2_SCRIPTS=\n'
  state+=$'DISK1_STAGE1_IMAGE=\nDISK1_STAGE2_IMAGE=\nDISK1_TRANSITION=\nDISK1_KERNEL_OPTIONS=\n'
  state+=$'DISK2_INSTALL=no\nDISK2_BROKEN=\nDISK2_STAGE0_SCRIPTS=\nDISK2_STAGE2_SCRIPTS=\n'
  state+=$'DISK2_STAGE1_IMAGE=\nDISK2_STAGE2_IMAGE=\nDISK2_TRANSITION=\nDISK2_KERNEL_OPTIONS=\n'
  state+=$'DISK1_INSTALL_ID=\nDISK1_STAGE1_PULL=\nDISK1_STAGE2_PULL=\n'
  state+=$'DISK2_INSTALL_ID=\nDISK2_STAGE1_PULL=\nDISK2_STAGE2_PULL=\n'
}

patch_state() {
  local key=$1 value=$2
  state=$(sed "s/^${key}=.*/${key}=${value}/" <<< "$state")
}

set_disk_install() {
  local diskN=$1 n
  case $diskN in
    disk1) n=1 ;;
    disk2) n=2 ;;
  esac
  patch_state "DISK${n}_INSTALL" yes
  patch_state "DISK${n}_STAGE1_IMAGE" "s1-${diskN}"
  patch_state "DISK${n}_STAGE2_IMAGE" "s2-${diskN}"
  patch_state "DISK${n}_INSTALL_ID" "id-${diskN}"
  patch_state "DISK${n}_STAGE1_PULL" "s1-${diskN}@sha256:1"
  patch_state "DISK${n}_STAGE2_PULL" "s2-${diskN}@sha256:2"
  patch_state "DISK${n}_STAGE0_SCRIPTS" fmt.sh
  patch_state "DISK${n}_STAGE2_SCRIPTS" post.sh
}

reset_fixture
base_state
set_disk_install disk1
fill_complete disk2 db-v1
patch_state NEXTBOOT disk2
patch_state ROLE_ID role-8f291a
expect_die nextboot_previous_role "no complete OS" preflight_installs
patch_state ROLE_ID ''
expect_die missing_role "ROLE_ID" preflight_installs

# broken non-install disk must not block
reset_fixture
base_state
set_disk_install disk1
fill_complete disk2 db-v1
patch_state NEXTBOOT disk2
patch_state DISK2_BROKEN "lookup failed"
preflight_installs
if [ "${install_device[disk1]}" = /dev/nvme1n1 ] &&
  [ -x "$work/disk1/stage0.d/fmt.sh" ] &&
  [ -x "$work/disk1/stage2.d/post.sh" ]; then
  echo "PASS: preflight ignores other broken and work dirs disk1"
  pass=$((pass + 1))
else
  echo "FAIL: preflight ignores other broken"
  failures=$((failures + 1))
fi

# both success
reset_fixture
base_state
set_disk_install disk1
set_disk_install disk2
patch_state NEXTBOOT disk2
preflight_installs
if [ "${install_device[disk1]}" = /dev/nvme1n1 ] &&
  [ "${install_device[disk2]}" = /dev/nvme2n1 ] &&
  [ "$(cat "$work/disk1/installation.json" "$work/disk2/installation.json")" = $'identity disk1 id-disk1\nidentity disk2 id-disk2' ] &&
  [ -x "$work/disk2/stage2.d/post.sh" ]; then
  echo "PASS: preflight both disks devices and fetch"
  pass=$((pass + 1))
else
  echo "FAIL: preflight both disks"
  failures=$((failures + 1))
fi

# DISK1_BROKEN blocks install
reset_fixture
base_state
set_disk_install disk1
patch_state DISK1_BROKEN "no STAGE1_IMAGE"
expect_die preflight_disk1_broken "cannot be installed" preflight_installs

# bad second disk (find_os_disk fails)
reset_fixture
base_state
set_disk_install disk1
set_disk_install disk2
find_os_disk() {
  case $1 in
    1) echo /dev/nvme1n1 ;;
    2) die "no disk 2" ;;
    *) die "bad find_os_disk $1" ;;
  esac
}
fill_complete disk1 working-os
snapshot_disk0
expect_die preflight_bad_disk2 "cannot find the disk for OS 2" preflight_installs
if disk0_unchanged; then
  echo "PASS: bad disk2 leaves disk0 unchanged"
  pass=$((pass + 1))
else
  echo "FAIL: bad disk2 changed disk0"
  failures=$((failures + 1))
fi

# missing images
reset_fixture
base_state
set_disk_install disk1
patch_state DISK1_STAGE2_IMAGE ""
expect_die preflight_missing_image "no stage 1 or stage 2 image" preflight_installs

# A request without an identity, and one that was replaced, stop before any disk changes.
reset_fixture
base_state
set_disk_install disk1
patch_state DISK1_INSTALL_ID ""
expect_die preflight_missing_identity "no installation ID" preflight_installs
patch_state DISK1_INSTALL_ID id-disk1
fail_installation="disk1 id-disk1"
fill_complete disk1 working-os
snapshot_disk0
expect_rc preflight_replaced_identity 1 preflight_installs
failure_code=75
expect_rc preflight_identity_retry 75 preflight_installs
expect_rc preflight_identity_disk0 0 disk0_unchanged

# missing nextboot OS
reset_fixture
base_state
set_disk_install disk1
patch_state NEXTBOOT disk2
expect_die preflight_bad_nextboot "no complete OS" preflight_installs

# nextboot satisfied by complete_os
reset_fixture
base_state
set_disk_install disk1
fill_complete disk2 db-v1
patch_state NEXTBOOT disk2
preflight_installs
echo "PASS: preflight nextboot satisfied by complete_os"
pass=$((pass + 1))

# detached disk 2: boot files complete on disk 0, no labelled volume, install disk 1 only
reset_fixture
base_state
set_disk_install disk1
fill_complete disk2 db-v1
patch_state NEXTBOOT disk2
disk2_volume_attached=
snapshot_disk0
expect_die preflight_detached_nextboot "volume with label DISK2 is missing" preflight_installs
if disk0_unchanged; then
  echo "PASS: detached nextboot disk leaves disk0 unchanged"
  pass=$((pass + 1))
else
  echo "FAIL: detached nextboot changed disk0"
  failures=$((failures + 1))
fi

# retain both installs path: valid nextboot volume and distinct install devices
reset_fixture
base_state
set_disk_install disk1
fill_complete disk1 working-os
fill_complete disk2 db-v1
patch_state NEXTBOOT disk2
preflight_installs
if [ "${install_device[disk1]}" = /dev/nvme1n1 ] &&
  [ -x "$work/disk1/stage0.d/fmt.sh" ]; then
  echo "PASS: preflight keeps nextboot disk2 volume while installing disk1"
  pass=$((pass + 1))
else
  echo "FAIL: preflight nextboot plus disk1 install"
  failures=$((failures + 1))
fi

# lookup failure on second disk leaves disk0 unchanged
reset_fixture
base_state
set_disk_install disk1
set_disk_install disk2
fail_lookup=s1-disk2@sha256:1
fill_complete disk1 working-os
snapshot_disk0
expect_rc preflight_lookup_second_fails 1 preflight_installs
if disk0_unchanged; then
  echo "PASS: lookup second disk leaves disk0 unchanged"
  pass=$((pass + 1))
else
  echo "FAIL: lookup second changed disk0"
  failures=$((failures + 1))
fi
if [ -x "$work/disk1/stage0.d/fmt.sh" ] && [ ! -d "$work/disk2" ]; then
  echo "PASS: lookup stops before disk2 fetch"
  pass=$((pass + 1))
else
  echo "FAIL: lookup should not finish disk2"
  failures=$((failures + 1))
fi

# network failure
reset_fixture
base_state
set_disk_install disk1
failure_code=75
fail_lookup=s1-disk1@sha256:1
expect_rc preflight_network 75 preflight_installs

# missing script fetch
reset_fixture
base_state
set_disk_install disk1
fail_get=scripts/fmt.sh
expect_rc preflight_get_fail 1 preflight_installs
failure_code=75
fail_get=scripts/post.sh
expect_rc preflight_stage2_script_retry 75 preflight_installs

# same device for both disks
reset_fixture
base_state
set_disk_install disk1
set_disk_install disk2
find_os_disk() { echo /dev/nvme1n1; }
expect_die preflight_same_device "same device" preflight_installs

# Reusing the function must not retain a previous target.
reset_fixture
base_state
preflight_installs
expect_rc no_stale_device 0 test "${#install_device[@]}" = 0

echo "preflight.sh: $pass passed, $failures failed"
[ "$failures" -eq 0 ]
