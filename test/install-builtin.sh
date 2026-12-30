#!/bin/bash
# Unit tests for install_builtin and parameterized install_os. Temp dirs only, no real disks.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
stage0_sh=$repo/stage0/rootfs/usr/local/lib/ec2-install-boot/stage0.sh
boot_disk_sh=$repo/rootfs/usr/local/lib/ec2-install-boot/boot-disk.sh
install_disk_sh=$repo/stage0/rootfs/usr/local/lib/ec2-install-boot/install-disk.sh
lib=$(dirname "$stage0_sh")
. "$stage0_sh"
. "$boot_disk_sh"
. "$install_disk_sh"
. "$repo/test/disk-assertions.sh"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
disk0=$tmp/disk0
work=$tmp/work
root=$tmp/root
pass=0
failures=0
request_at=2026-12-26T12:00:00.123456789Z
request_at_new=2026-12-26T13:00:00.000000000Z

say() { :; }

write_show_file() {
  printf '%s' "$state" > "$work/show.state"
}

supersede_show_file() {
  sed "s/^REQUEST_AT=.*/REQUEST_AT=$request_at_new/" "$work/show.state" > "$work/show.state.new"
  mv -f "$work/show.state.new" "$work/show.state"
}
die() { echo "die: $*" >&2; exit 1; }

wipefs() { echo "$*" > "$work/wipe"; }
mkfs.ext4() {
  local label= arg device=${!#}
  while [ $# -gt 0 ]; do
    arg=$1
    shift
    case $arg in
      -L) label=$1; shift ;;
    esac
  done
  echo "$label $device" > "$work/last-mkfs"
}
mount() { echo "$*" > "$work/mounted"; }
umount() { [ "$1" = "$root" ]; }
sync() { :; }
udevadm() { :; }
blkid() {
  case "$*" in
    "-L PERSISTENT") [ "$volume" != absent ] || return 1; echo /dev/fixture ;;
    "-o value -s TYPE /dev/fixture")
      [ "$volume" != failed ] || return 1
      echo "$volume" ;;
    *) die "unexpected blkid $*" ;;
  esac
}
value() { sed -n "s/^$1=//p" <<< "$state"; }

check_init() { [ -x "$root/sbin/init" ] || die "no init in image"; }
find_kernel() { return 1; }
drop_disk_caches() { :; }

# Use real tar streams and the real unpack pipeline. The device commands above
# only record the requests. The filesystem and boot images are tiny fixtures.
ec2-install-boot() {
  case "$1 $2" in
    "export s"*)
      case $2 in
        s1-*@sha256:1)
          [ "$cancel" != stage1 ] || supersede_show_file
          [ "$failure" != stage1 ] || return 1
          tar -C "$work/payload" -cf - stage1-vmlinuz stage1-initrd.img stage1.sha256 ;;
        s2-*@sha256:2)
          [ "$cancel" != stage2 ] || supersede_show_file
          [ "$failure" != no_data ] || return 75
          : > "$work/os/stage2-bytes-touched"
          tar -C "$work/os" -cf - . ;;
        *) die "unexpected image $2" ;;
      esac
      ;;
    "self show")
      if [ "$failure" = s3_after_data ] && [ -f "$work/os/stage2-bytes-touched" ]; then
        return 75
      fi
      cat "$work/show.state" ;;
    *) die "unexpected ec2-install-boot $*" ;;
  esac
}

base_state() {
  state=$'INSTANCE_ID=i-test\nROLE_ID=role-7b382c\nHOLD=no\nBOOT=disk0\nPROBLEM=\nNEXTBOOT=\n'
  state+="REQUEST_AT=$request_at"$'\n'
  state+=$'DISK1_INSTALL=no\nDISK1_BROKEN=\nDISK1_STAGE0_SCRIPTS=\nDISK1_STAGE2_SCRIPTS=\n'
  state+=$'DISK1_STAGE1_IMAGE=\nDISK1_STAGE2_IMAGE=\nDISK1_TRANSITION=\nDISK1_KERNEL_OPTIONS=\n'
  state+=$'DISK2_INSTALL=no\nDISK2_BROKEN=\nDISK2_STAGE0_SCRIPTS=\nDISK2_STAGE2_SCRIPTS=\n'
  state+=$'DISK2_STAGE1_IMAGE=\nDISK2_STAGE2_IMAGE=\nDISK2_TRANSITION=\nDISK2_KERNEL_OPTIONS=\n'
  state+=$'DISK1_INSTALL_ID=\nDISK1_STAGE1_PULL=\nDISK1_STAGE2_PULL=\n'
  state+=$'DISK2_INSTALL_ID=\nDISK2_STAGE1_PULL=\nDISK2_STAGE2_PULL=\n'
}

patch_state() {
  state=$(sed "s/^${1}=.*/${1}=${2}/" <<< "$state")
  write_show_file
}

reset_fixture() {
  base_state
  rm -rf "${disk0:?}"/* "${work:?}"/* "${root:?}"/*
  mkdir -p "$disk0/disk1" "$disk0/disk2" "$work/disk1/stage2.d" "$work/disk2/stage2.d"
  install_device=()
  failure=
  volume=absent
  cancel=
  write_show_file
  mkdir -p "$work/payload" "$work/os/etc" "$work/os/sbin"
  printf vmlinuz > "$work/payload/stage1-vmlinuz"
  printf initrd > "$work/payload/stage1-initrd.img"
  (cd "$work/payload" && sha256sum stage1-vmlinuz stage1-initrd.img > stage1.sha256)
  printf '#!/bin/sh\n' > "$work/os/sbin/init"
  chmod +x "$work/os/sbin/init"
  echo '# DISK2 is not a root entry' > "$work/os/etc/fstab"
}

set_install_disk() {
  local diskN=$1 n
  n=${diskN#disk}
  patch_state "DISK${n}_INSTALL" yes
  patch_state "DISK${n}_STAGE1_IMAGE" "s1-${diskN}"
  patch_state "DISK${n}_STAGE2_IMAGE" "s2-${diskN}"
  patch_state "DISK${n}_INSTALL_ID" "id-${diskN}"
  patch_state "DISK${n}_STAGE1_PULL" "s1-${diskN}@sha256:1"
  patch_state "DISK${n}_STAGE2_PULL" "s2-${diskN}@sha256:2"
  echo "{\"installation_id\":\"id-$diskN\"}" > "$work/$diskN/installation.json"
  patch_state "DISK${n}_TRANSITION" switchroot
  patch_state "DISK${n}_KERNEL_OPTIONS" ''
  install_device[$diskN]=$tmp/device-$n
  write_show_file
  printf '#!/bin/bash\n# disk %s only\n' "$diskN" > "$work/$diskN/stage2.d/10-${diskN}.sh"
}

has_image() { [ -s "$disk0/$1/image" ]; }

# install not requested
reset_fixture
set_install_disk disk1
patch_state DISK1_INSTALL no
expect_die not_requested "not requested" install_builtin disk1

# missing preflight device
reset_fixture
set_install_disk disk1
install_device=()
expect_die no_device "no device" install_builtin disk1

# disk1 built-in: label, fstab, stage2 scripts, completion on disk 0
reset_fixture
printf '# no final newline' > "$work/os/etc/fstab"
ln -s /nowhere/identity "$work/os/etc/ec2-install-boot.json"
set_install_disk disk1
begin_install disk1
install_builtin disk1
if [ "$(cat "$work/last-mkfs")" = "DISK1 $tmp/device-1" ] &&
  ! grep -q PERSISTENT "$root/etc/fstab" &&
  grep -qFx 'LABEL=DISK1 / ext4 defaults 0 1' "$root/etc/fstab" &&
  [ -f "$root/etc/ec2-install-boot/stage2.d/10-disk1.sh" ] &&
  [ ! -L "$root/etc/ec2-install-boot.json" ] &&
  cmp -s "$work/disk1/installation.json" "$root/etc/ec2-install-boot.json" &&
  [ "$(cat "$root/etc/ec2-install-boot.installed")" = s2-disk1 ] &&
  complete_os disk1 && [ "$(cat "$disk0/disk1/image")" = s2-disk1 ]; then
  echo "PASS: install_builtin disk1"
  pass=$((pass + 1))
else
  echo "FAIL: install_builtin disk1"
  failures=$((failures + 1))
fi

# Only an active entry for the data volume at /data counts.
for volume_type in xfs existing failed ''; do
  reset_fixture
  set_install_disk disk1
  begin_install disk1
  volume=$volume_type
  echo '# LABEL=PERSISTENT /data ext4 defaults 0 2' >> "$work/os/etc/fstab"
  case $volume in
    xfs)
      printf 'LABEL=DISK1 / ext4 defaults 0 1\nLABEL=PERSISTENT /other xfs defaults 0 2\n# no final newline' >> "$work/os/etc/fstab"
      install_builtin disk1
      grep -Fx 'LABEL=PERSISTENT /data xfs defaults,nofail 0 2' "$root/etc/fstab" ;;
    existing)
      volume=failed
      echo '  LABEL=PERSISTENT  /data ext4 ro,nofail 0 2' >> "$work/os/etc/fstab"
      install_builtin disk1
      [ "$(grep -c PERSISTENT "$root/etc/fstab")" = 2 ] ;;
    *)
      expect_die "type_${volume:-empty}" "filesystem type" install_builtin disk1
      if grep -q '^LABEL=PERSISTENT' "$root/etc/fstab"; then die "invalid data entry"; fi ;;
  esac
done

# disk2 isolation from disk1 device and scripts
reset_fixture
set_install_disk disk1
set_install_disk disk2
patch_state DISK1_INSTALL no
printf only-disk1 > "$work/disk1/stage2.d/only"
printf only-disk2 > "$work/disk2/stage2.d/only"
begin_install disk2
install_builtin disk2
if [ "$(cat "$work/wipe")" = "-qa $tmp/device-2" ] &&
  [ "$(cat "$work/mounted")" = "$tmp/device-2 $root" ] &&
  [ "$(cat "$root/etc/ec2-install-boot.installed")" = s2-disk2 ] &&
  [ "$(cat "$work/last-mkfs")" = "DISK2 $tmp/device-2" ] &&
  grep -qFx 'LABEL=DISK2 / ext4 defaults 0 1' "$root/etc/fstab" &&
  [ "$(cat "$root/etc/ec2-install-boot/stage2.d/only")" = only-disk2 ] &&
  ! has_image disk1 && complete_os disk2; then
  echo "PASS: install_builtin disk2 isolated"
  pass=$((pass + 1))
else
  echo "FAIL: install_builtin disk2 isolated"
  failures=$((failures + 1))
fi

# stage 2 failure during install_os leaves no completion marker on disk 0
reset_fixture
set_install_disk disk1
begin_install disk1
rm "$work/os/sbin/init"
expect_die init_fails "no init" install_builtin disk1
if has_image disk1; then
  echo "FAIL: init failure left image on disk 0"
  failures=$((failures + 1))
else
  echo "PASS: init failure no image on disk 0"
  pass=$((pass + 1))
fi

reset_fixture
set_install_disk disk1
begin_install disk1
failure=stage1
expect_rc stage1_export_fails 1 install_builtin disk1
expect_rc no_image_after_failed_export 1 has_image disk1
expect_rc stage2_not_started 1 test -e "$work/wipe"

reset_fixture
set_install_disk disk2
begin_install disk2
failure=no_data
expect_rc stage2_network_retry 75 install_builtin disk2
expect_rc no_format_without_data 1 test -e "$work/wipe"
expect_rc no_marker_without_data 1 has_image disk2

# Operator cancels after stage 1 bytes: graceful stop, OS volume untouched.
reset_fixture
set_install_disk disk1
printf 'os-intact' > "$tmp/device-1"
cancel=stage1
expect_rc cancel_after_stage1 0 install_builtin disk1
if [ "$(cat "$tmp/device-1")" = os-intact ] && [ ! -e "$work/wipe" ] && ! has_image disk1; then
  echo "PASS: cancel after stage1 leaves OS volume intact"
  pass=$((pass + 1))
else
  echo "FAIL: cancel after stage1"
  failures=$((failures + 1))
fi

# S3 read fails with 75 only after the first stage 2 bytes: no wipe, no finish.
reset_fixture
set_install_disk disk1
begin_install disk1
failure=s3_after_data
expect_rc s3_retry_after_stage2_data 75 install_builtin disk1
if [ -f "$work/os/stage2-bytes-touched" ]; then
  echo "PASS: s3 retry followed stage 2 export bytes"
  pass=$((pass + 1))
else
  echo "FAIL: s3 retry before stage 2 export bytes"
  failures=$((failures + 1))
fi
expect_rc no_wipe_on_s3_retry 1 test -e "$work/wipe"
expect_rc no_marker_on_s3_retry 1 has_image disk1

# Operator cancels after the first stage 2 bytes: fail before wipefs, OS volume intact.
reset_fixture
set_install_disk disk1
printf 'os-intact' > "$tmp/device-1"
cancel=stage2
expect_die cancel_before_wipe "stopping before wipe" install_builtin disk1
if [ "$(cat "$tmp/device-1")" = os-intact ] && [ ! -e "$work/wipe" ] && ! has_image disk1; then
  echo "PASS: cancel before wipe leaves OS volume intact"
  pass=$((pass + 1))
else
  echo "FAIL: cancel before wipe"
  failures=$((failures + 1))
fi

reset_fixture
set_install_disk disk1
write_install_context disk1
printf disk1 > "$work/active-disk"
sed -i 's/role-7b382c/role-8f291a/' "$work/show.state"
run_changed_role() { EIB_DISK=1 run_script_builtin; }
expect_die builtin_role_changed "stopping the built-in install" run_changed_role
expect_rc role_change_no_wipe 1 test -e "$work/wipe"
expect_rc role_change_no_image 1 has_image disk1

# Another tool replaced the install request alone. The old one stops before the wipe.
reset_fixture
set_install_disk disk1
sed -i 's/^DISK1_INSTALL_ID=.*/DISK1_INSTALL_ID=id-newer/' "$work/show.state"
expect_rc replaced_install 0 install_builtin disk1
expect_rc replaced_install_no_wipe 1 test -e "$work/wipe"
expect_rc replaced_install_no_image 1 has_image disk1

# Built-in child reads the saved request snapshot, not a fresh setting change.
reset_fixture
set_install_disk disk1
printf 'script-intact' > "$tmp/device-1"
write_install_context disk1
printf disk1 > "$work/active-disk"
state=$(< "$work/disk1/request.state")
supersede_show_file
run_builtin_child() { EIB_DISK=1 run_script_builtin; }
expect_die builtin_child_cancel "stopping the built-in install" run_builtin_child
if [ "$(cat "$tmp/device-1")" = script-intact ] && [ ! -e "$work/wipe" ]; then
  echo "PASS: built-in child cancel before wipe"
  pass=$((pass + 1))
else
  echo "FAIL: built-in child cancel before wipe"
  failures=$((failures + 1))
fi

echo "install-builtin.sh: $pass passed, $failures failed"
[ "$failures" -eq 0 ]
