#!/bin/bash
# Unit tests for start_os on disk1 and disk2. Temp fixtures only; stubs, no devices or reboots.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
lib=$repo/rootfs/usr/local/lib/ec2-install-boot
stage1_sh=$repo/stage1/rootfs/usr/local/lib/ec2-install-boot/stage1.sh
kernel_ver=test-kernel

cp() {
  case $1 in
    -a)
      if [[ $2 == /lib/modules/* ]]; then
        mkdir -p "$3"
        touch "$3/dummy"
        return 0
      fi
      ;;
  esac
  echo "unexpected cp $*" >&2
  return 1
}

# shellcheck source=/dev/null
. "$stage1_sh"
. "$repo/test/disk-assertions.sh"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# The production functions clear EXIT on success. Keep fixture cleanup in the parent.
(
disk0=$tmp/disk0
work=$tmp/work
root=$tmp/root
os1=$tmp/os1
os2=$tmp/os2
value() { sed -n "s/^$1=//p" <<< "$state"; }
state=$'INSTANCE_ID=i-test\nROLE_ID=role-7b382c'
pass=0
failures=0
steps=()
isolate_rc=0
kexec_rc=0

say() { echo "say: $*" >> "$work/log"; }
die() { say "$*"; echo "$*" >&2; exit 1; }

ec2-install-boot() {
  [[ $1 = self && $2 = status ]] || die "unexpected ec2-install-boot $*"
  shift 2
  [ "$stage1_disk0_mounted" = yes ] || die "status after disk 0 unmount"
  echo "$*" >> "$work/status"
  steps+=(status)
  return 0
}

udevadm() {
  [ "$*" = settle ] || die "unexpected udevadm $*"
  steps+=(settle)
}

blkid() {
  [ "$1" = -L ] || die "unexpected blkid $*"
  case $2 in
    DISK1) echo "$os1" ;;
    DISK2) echo "$os2" ;;
    *) return 1 ;;
  esac
}

mount() {
  case $* in
    -o\ ro\ "$os1"\ "$root")
      command cp -a "$os1/." "$root/"
      steps+=(mount-ro-disk1)
      ;;
    -o\ ro\ "$os2"\ "$root")
      command cp -a "$os2/." "$root/"
      steps+=(mount-ro-disk2)
      ;;
    -o\ remount,rw\ "$root")
      steps+=(remount-rw)
      ;;
    -o\ remount,ro\ "$root")
      steps+=(remount-ro)
      ;;
    *) die "unexpected mount $*" ;;
  esac
}

umount() {
  case $* in
    "$root") steps+=(umount-root) ;;
    "$disk0")
      [ "$stage1_disk0_mounted" = yes ] || die "umount disk0 when not mounted"
      stage1_disk0_mounted=no
      steps+=(umount-disk0)
      ;;
    -q\ "$root") ;;
    *) die "unexpected umount $*" ;;
  esac
}

systemctl() {
  case $* in
    --no-block\ isolate\ ec2-install-boot-switch-root.target)
      steps+=(isolate)
      return "$isolate_rc" ;;
    kexec)
      steps+=(kexec)
      return "$kexec_rc" ;;
    *) die "unexpected systemctl $*" ;;
  esac
}

kexec() {
  [ "$stage1_disk0_mounted" = yes ] || die "kexec load after disk 0 unmount"
  [ "$#" = 4 ] || die "kexec options split across arguments"
  steps+=("kexec-load:$*")
}

uname() {
  [ "$1" = -r ] && echo "$kernel_ver"
}

in_root() { echo "$1"; }

check_init() {
  [ -x "$root/sbin/init" ] || die "$1 has no init"
}

find_kernel() {
  if [ -f "$root/boot/vmlinuz-$kernel_ver" ] && [ -f "$root/boot/initrd.img-$kernel_ver" ]; then
    echo "$root/boot/vmlinuz-$kernel_ver $root/boot/initrd.img-$kernel_ver"
  fi
}

setup_os() {
  local tree=$1 image=$2
  rm -rf "$tree"
  mkdir -p "$tree/sbin" "$tree/usr/lib/systemd" "$tree/etc" "$tree/lib/modules"
  printf '%s\n' "$image" > "$tree/etc/ec2-install-boot.installed"
  touch "$tree/sbin/init" "$tree/usr/lib/systemd/systemd"
  chmod +x "$tree/sbin/init" "$tree/usr/lib/systemd/systemd"
  mkdir -p "$tree/lib/modules/$kernel_ver"
}

reset_run() {
  stage1_disk0_mounted=yes
  isolate_rc=0
  kexec_rc=0
  steps=()
  rm -rf "${disk0:?}"/* "${work:?}"/* "$root"
  mkdir -p "$disk0/disk1" "$disk0/disk2" "$work" "$root"
  setup_os "$os1" web-v1
  setup_os "$os2" web-v2
  printf switchroot > "$disk0/disk1/transition"
  printf switchroot > "$disk0/disk2/transition"
  printf 'set kernel_options=""\n' > "$disk0/disk1/options.cfg"
  printf 'set kernel_options="isolcpus=2-7 nohz_full=2-7"\n' > "$disk0/disk2/options.cfg"
  printf '%s\n' "$state" > "$disk0/disk1/owner"
  printf '%s\n' "$state" > "$disk0/disk2/owner"
  printf web-v1 > "$disk0/disk1/image"
  printf web-v2 > "$disk0/disk2/image"
}

reset_run
start_os disk1
expect_out disk1_status 'starts disk1 web-v1 web-v2' cat "$work/status"
expect_out disk1_boot_order 'settle mount-ro-disk1 status umount-disk0 isolate' echo "${steps[*]}"

reset_run
rm -rf "$os2/lib/modules/$kernel_ver"
start_os disk2
expect_rc disk2_switch 0 grep -Fxq 'starts disk2 web-v1 web-v2' "$work/status"
expect_rc disk2_mount 0 grep -q mount-ro-disk2 <<< "${steps[*]}"
expect_out disk2_modules_msg "say: copied the modules of the kernel $kernel_ver to disk2" \
  grep '^say: copied' "$work/log"

reset_run
printf kexec > "$disk0/disk2/transition"
setup_os "$os2" web-v2-k
printf web-v2-k > "$disk0/disk2/image"
mkdir -p "$os2/boot"
touch "$os2/boot/vmlinuz-$kernel_ver" "$os2/boot/initrd.img-$kernel_ver"
start_os disk2
expect_rc disk2_kexec_status 0 grep -Fxq 'starts disk2 web-v1 web-v2-k' "$work/status"
kexec_step=
for s in "${steps[@]}"; do
  case $s in kexec-load:*) kexec_step=$s ;; esac
done
expect_out disk2_kexec_cmd \
  "kexec-load:-l $root/boot/vmlinuz-$kernel_ver --initrd=$root/boot/initrd.img-$kernel_ver --command-line=root=LABEL=DISK2 ro console=ttyS0 selinux=0 systemd.tty.term.console=dumb isolcpus=2-7 nohz_full=2-7" \
  printf '%s' "$kexec_step"

reset_run
chmod -x "$os1/sbin/init"
expect_die no_init 'has no init' start_os disk1
expect_rc no_init_no_starts 1 test -e "$work/status"

reset_run
rm "$os2/etc/ec2-install-boot.installed"
expect_die no_installed 'no complete install' start_os disk2
expect_rc no_installed_no_starts 1 test -e "$work/status"

reset_run
printf other > "$disk0/disk1/image"
expect_die wrong_image 'does not match disk 0' start_os disk1
expect_rc mismatch_no_starts 1 test -e "$work/status"

reset_run
isolate_rc=1
expect_die isolate_refused 'systemd refused the switch root' start_os disk1
expect_out status_before_refuse 'starts disk1 web-v1 web-v2' cat "$work/status"

reset_run
printf kexec > "$disk0/disk1/transition"
expect_die no_kernel 'cannot be booted by kexec' start_os disk1
expect_rc no_kernel_no_starts 1 test -e "$work/status"

reset_run
printf kexec > "$disk0/disk1/transition"
mkdir -p "$os1/boot"
touch "$os1/boot/vmlinuz-$kernel_ver" "$os1/boot/initrd.img-$kernel_ver"
kexec_rc=1
expect_die kexec_refused 'systemd refused kexec' start_os disk1

echo "start-os.sh: $pass passed, $failures failed"
[ "$failures" = 0 ]
)
