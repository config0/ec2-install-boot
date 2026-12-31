#!/bin/bash
# Boots disk.raw in QEMU next to a fake of AWS and a registry, through the three stages. The operator uses
# only the CLI, /out/ec2-install-boot, and only mistakes are made by hand. Before a boot the test asks
# "instance show" what the machine will do, and compares that with what it does.
# QEMU runs with -no-reboot, so each boot of a stage is one run: a reboot ends it.
#   usage: test/boot.sh          the cases in CASES (default all), JOBS at a time (default 2, each takes 2 GB of RAM)
#          test/boot.sh <case>   one case, with the fakes already running
# CASES picks cases by number: "2" runs 2a, 2b and 2c, and "2a" only that. The k-th case in the list below is the instance
# i-k, which talks to port 9000+k. The longest cases come first.
# The pairs: stage 1 from the fake registry, built by "task qemu" from the boot images ROCKY and
# UBUNTU (commit tags on Docker Hub), and stage 2 those same images, pulled by the instance itself.
# The pair "local" is stage 1 of Ubuntu and the test image nokernel, both from the fake registry.
set -euo pipefail
s3=/tmp/s3 switches=/tmp/switches
all='17-unreachable 11-memory 1-fresh 2a-rocky10 2b-ubuntu 2c-rocky9 3-reboot 4-hold 5-reinstall 6-blue-green 7-corrupt
  8-missing-image 9-killed-write 10-kexec 12-free 13-scripts 14-no-init 15-which-disk 16-data-disks 18-broken-definition
  19-scripts-install 20-no-data 21-switch-refused 22-dual-setup 23-partial-install 24-bad-second-image 25-missing-os 26-standby'

if [ $# = 0 ]; then
  # Seed the shared bucket once before the fake starts serving parallel cases.
  mkdir -p $s3/definitions/default $s3/teams/test/app/{web,worker} $s3/used $switches/i-{1..30}
  echo TRANSITION=switchroot > "$s3/definitions/default/definition.env"
  # Both boot stages read the names under teams/, so they must accept the markers of the team and the application.
  date +%s | tee "$s3/teams/test/.created_at" > "$s3/teams/test/app/.created_at"
  echo DEFINITION=default > "$s3/teams/test/app/web/definition.env"
  touch "$s3/teams/test/app/web/role-web.id"
  n=0
  for c in $all; do
    n=$((n + 1))
    id=i-$n
    if [ "$c" = 26-standby ]; then
      touch "$switches/$id/STANDBY" "$s3/teams/test/app/worker/role-worker.id"
      registry=10.0.2.2:$((9000 + n))
      cat > "$s3/teams/test/app/worker/definition.env" <<EOF
DEFINITION=default
STAGE1_IMAGE=$registry/stage1-ubuntu
STAGE2_IMAGE=$registry/nokernel
KERNEL_OPTIONS=eib.role=test/app/worker
EOF
    else
      mkdir -p "$s3/instances/$id/assigned/test/app"
      touch "$s3/used/$id" "$s3/instances/$id/assigned/test/app/web"
    fi
  done
  # The CLI looks up the images under the address at which the machines reach the fakes.
  ip address add 10.0.2.2/32 dev lo
  # memwatch.img: a second initramfs for stage 0 in case 11. It reports MemAvailable every second.
  mkdir -p /tmp/memwatch/etc/systemd/system/sysinit.target.wants
  cat > /tmp/memwatch/etc/systemd/system/memwatch.service <<'EOF'
[Unit]
Description=Report MemAvailable every second, for the test
DefaultDependencies=no

[Service]
ExecStart=/bin/sh -c 'while :; do echo "MEMWATCH $(grep MemAvailable /proc/meminfo)"; sleep 1; done'
EOF
  ln -s ../memwatch.service /tmp/memwatch/etc/systemd/system/sysinit.target.wants/
  (cd /tmp/memwatch && find . | cpio -o -H newc --quiet) > /tmp/memwatch.img

  fake $s3 /out/images $switches > /tmp/fake.out 2> /tmp/fake.log &
  until grep -q ready /tmp/fake.out; do
    kill -0 $! || { cat /tmp/fake.log; exit 1; }
    sleep 0.2
  done
  picked=$(for n in ${CASES:-}; do
    tr -s ' ' '\n' <<< "$all" | grep -E "^$n[a-z]?-" || { echo "there is no case $n" >&2; exit 1; }
  done)
  # CI takes every Nth case, starting at zero. Keep all intact for the instance IDs and ports.
  picked=${picked:-$all}
  if [ -n "${QEMU_SHARD:-}" ]; then
    picked=$(tr -s '[:space:]' '\n' <<< "$picked" |
      awk -v shard="$QEMU_SHARD" -v count="${QEMU_SHARDS:?}" '(NR - 1) % count == shard')
    [ -n "$picked" ] || { echo "empty QEMU shard $QEMU_SHARD" >&2; exit 1; }
  fi
  xargs -P "${JOBS:-2}" -n 1 "$0" <<< "$picked"
  exit
fi

n=0
for c in $all; do
  n=$((n + 1))
  [ "$c" != "$1" ] || break
done
id=i-$n
dir=$(mktemp -d)
log=$dir/serial.log
part="$dir/disk0?offset=1048576"
qemu=
export AWS_ACCESS_KEY_ID=AKIDOPERATOR AWS_SECRET_ACCESS_KEY=secret AWS_REGION=eu-west-1
export AWS_ENDPOINT_URL=http://127.0.0.1:$((9000 + n)) EC2_INSTALL_BOOT_BUCKET=my-bucket

name=$1
fail() {
  [ -s "$log" ] || echo "the machine printed nothing on the serial console"
  cat "$log"
  echo "The commands of the operator:"
  cat "$dir/cli.log" || true
  echo "FAIL: $name: $*" >&2
  exit 1
}
# The disks of a case take up to a few GB, so they go when the case ends. fail prints the log first.
trap '[ -z "$qemu" ] || kill "$qemu" 2>/dev/null || true; rm -f "$switches/$id/DISK2"; rm -rf "$dir"' EXIT

# cli <argument>...: a command of the operator.
cli() {
  echo "\$ ec2-install-boot $*" >> "$dir/cli.log"
  /out/ec2-install-boot "$@" >> "$dir/cli.log" 2>&1 || fail "ec2-install-boot $* ended with $?"
}

# orders <command>: the operator gives this instance an order, and EC2 reboots it. The fake EC2 only notes the
# reboot, and the test then starts QEMU again.
orders() {
  local action=$1
  shift
  rm -f "$switches/$id/rebooted"
  case $action in
    reboot) cli instance reboot "$id" "$@" ;;
    install) cli instance install "$id" --disk 1 --boot 1 --reboot "$@" ;;
    *) cli instance "$action" "$id" --reboot "$@" ;;
  esac
  [ -e "$switches/$id/rebooted" ] || fail "instance $action did not ask EC2 for a reboot"
}

# refuses <pattern> <argument>...: the CLI refuses a command of the operator and says why.
refuses() {
  local said
  ! said=$(/out/ec2-install-boot "${@:2}" 2>&1) || fail "ec2-install-boot ${*:2} was not refused"
  grep -q -- "$1" <<< "$said" || fail "ec2-install-boot ${*:2} does not say '$1': $said"
}

show() { /out/ec2-install-boot instance show "$id" 2>> "$dir/cli.log"; }

# Compare one snapshot of the CLI output with the expected fields.
check_fields() {
  local shown=$1 field
  shift
  for field in "$@"; do
    grep -Fxq -- "$field" <<< "$shown" || fail "instance show is missing $field: $shown"
  done
}

# boot_disk0_body: the nonempty request id in boot/disk0. Other boot markers stay empty objects.
boot_disk0_body() {
  local body f="$s3/instances/$id/boot/disk0"
  [ -e "$f" ] || fail "boot/disk0 is not in S3"
  body=$(tr -d '\n' < "$f")
  [ -n "$body" ] || fail "boot/disk0 is empty in S3"
  printf '%s' "$body"
}

# write_boot_disk0_request: hand-written S3 that asks for the memory OS, with a fresh request id.
write_boot_disk0_request() {
  mkdir -p "$s3/instances/$id/boot"
  printf '%s\n' "test-$name-$RANDOM-$(date +%s%N)" > "$s3/instances/$id/boot/disk0"
}

# write_install <disk> <image>: diskN/install by hand, for both stages, with a digest that no registry has.
write_install() {
  local digest
  digest=sha256:$(printf '0%.0s' {1..64})
  mkdir -p "$s3/instances/$id/disk$1"
  printf '{"installation_id":"%s","stage1_image":"%s","stage1_digest":"%s","stage2_image":"%s","stage2_digest":"%s"}\n' \
    "$(< /proc/sys/kernel/random/uuid)" "$2" "$digest" "$2" "$digest" > "$s3/instances/$id/disk$1/install"
}

# check_installation <disk>: the record in S3 names the image and is the same as the one in the installed OS.
check_installation() {
  local record="$s3/instances/$id/disk$1/installed.json" target=$dir/disk1
  [ "$1" = 1 ] || target=$dir/os2
  [ -s "$record" ] || fail "disk$1/installed.json is not in S3"
  grep -Fq "\"stage2_image\":\"$stage2_image\"" "$record" || fail "disk$1/installed.json names another image: $(< "$record")"
  cmp "$record" <(debugfs -R 'cat /etc/ec2-install-boot.json' "$target" 2> /dev/null) ||
    fail "/etc/ec2-install-boot.json on disk $1 is not the record in S3"
}

predicts() {
  local shown
  shown=$(show)
  case $1 in
    install) check_fields "$shown" STATE=6 REQUESTED_BOOT=disk0 DISK1_INSTALL=yes NEXTBOOT=disk1 ;;
    stage2) check_fields "$shown" STATE=3 REQUESTED_BOOT=disk1 DISK1_INSTALL=no HOLD=no ;;
    memory) check_fields "$shown" STATE=2 REQUESTED_BOOT=disk0 DISK1_INSTALL=no DISK2_INSTALL=no ;;
    hold) check_fields "$shown" STATE=1 REQUESTED_BOOT=disk0 HOLD=yes ;;
    *) fail "predicts does not know $1" ;;
  esac
}

# reports <status> [KEY=value]... [log pattern]...: check only the journal for log patterns.
reports() {
  local shown lines p
  shown=$(show)
  check_fields "$shown" "STATUS=$1"
  shift
  while [ $# -gt 0 ] && [[ $1 =~ ^[A-Z][A-Z0-9_]*= ]]; do
    check_fields "$shown" "$1"
    shift
  done
  lines=$(awk '/^STATUS_LOG=/{loglines=1; next} loglines && !/^  /{exit} loglines' <<< "$shown")
  for p in "$@"; do
    grep -q -- "$p" <<< "$lines" || fail "the status log has no '$p': $shown"
  done
}

# QEMU has no EBS device names, so stage 0 identifies the second OS disk by label.
# Keep it in this case's directory with the other temporary disks.
attach_disk2() {
  truncate -s 4G "$dir/os2"
  mkfs.ext4 -q -L DISK2 -O ^orphan_file,^metadata_csum_seed "$dir/os2"
  touch "$switches/$id/DISK2"
}

# bootindex: without it the BIOS boots the disk that answers first, and that is sometimes disk 1.
boot() {  # boot [qemu option]...: start the instance. It keeps its disks from boot to boot.
  local disk2_drive=()
  if [ -f "$dir/persistent" ]; then
    set -- "$@" -drive "file=$dir/persistent,if=none,id=dp,format=raw" -device nvme,drive=dp,serial=persistent
  fi
  if [ -f "$dir/os2" ]; then
    disk2_drive=(-drive "file=$dir/os2,if=none,id=d2os,format=raw" -device nvme,drive=d2os,serial=os2)
  fi
  : > "$log"
  qemu-system-x86_64 -enable-kvm -cpu host -m 2048 -display none -no-reboot -serial "file:$log" \
    -drive "file=$dir/disk0,if=none,id=d0,format=raw" -device nvme,drive=d0,serial=disk0,bootindex=1 \
    -drive "file=$dir/disk1,if=none,id=d1,format=raw" -device nvme,drive=d1,serial=disk1 \
    -netdev user,id=n0 -device virtio-net-pci,netdev=n0 "${disk2_drive[@]}" "$@" &
  qemu=$!
}

in_order() {  # in_order <pattern>...: the log has every pattern, each one after the one before it
  local p at=0 line
  for p in "$@"; do
    line=$(grep -an -m 1 -- "$p" < <(tail -n "+$((at + 1))" "$log")) || { missing=$p; return 1; }
    at=$((at + ${line%%:*}))
  done
}

stop() {  # stop: turn the instance off
  kill "$qemu" 2>/dev/null || true
  wait "$qemu" 2>/dev/null || true
  qemu=
}

# expect <pattern>...: wait until the patterns are in the log in this order, then turn the instance off.
expect() {
  for _ in $(seq 900); do
    in_order "$@" && break
    grep -q 'Kernel panic' "$log" && break
    [[ "$*" != *FAILED* ]] && grep -q 'FAILED, staying in the memory OS' "$log" && break
    kill -0 "$qemu" 2>/dev/null || break
    sleep 1
  done
  stop
  in_order "$@" || fail "the log has no '$missing' after the patterns before it"
}

# rebooted <pattern>...: wait until the instance reboots, which ends QEMU, and check the log.
rebooted() {
  for _ in $(seq "${reboot_wait:-900}"); do
    kill -0 "$qemu" 2>/dev/null || break
    grep -q 'Kernel panic' "$log" && break
    [[ "$*" != *FAILED* ]] && grep -q 'FAILED, staying in the memory OS' "$log" && break
    sleep 1
  done
  kill -0 "$qemu" 2>/dev/null && fail "the instance did not reboot"
  stop
  grep -q 'reboot: Restarting system' "$log" || fail "QEMU ended without a reboot"
  in_order "$@" || fail "the log has no '$missing' after the patterns before it"
}

wait_log() {  # wait_log <pattern>: wait until the log has the pattern, and leave the instance running
  for _ in $(seq 900); do
    grep -aq -- "$1" "$log" && return
    kill -0 "$qemu" 2>/dev/null || break
    sleep 1
  done
  fail "the log has no '$1'"
}

# retry_lines_at_least <n>: while S3 answers 503, the log must reach n lines of $unreachable before it is turned on again.
retry_lines_at_least() {
  local want=$1 n
  for _ in $(seq 45); do
    n=$(grep -c -- "$unreachable" "$log" || true)
    [ "$n" -ge "$want" ] && return 0
    kill -0 "$qemu" 2>/dev/null || fail "the guest stopped while S3 was down"
    grep -q 'reboot: Restarting system' "$log" && fail "the memory OS rebooted while S3 was still down"
    sleep 2
  done
  fail "wanted at least $want lines of '$unreachable', got $n"
}

refuse() { ! grep -q -- "$1" "$log" || fail "the log has '$1'"; }
clean() { sed 's/\x1b\[[0-9;]*m//g; s/\r//' "$log"; }
on_disk0() { grep -q "/$1/" <<< "$(debugfs -R 'ls -p /' "$part" 2>/dev/null)"; }
disk0_has() { debugfs -R "stat /$1" "$part" 2>/dev/null | grep -q Type:; }
disk0_cat() { debugfs -R "cat /$1" "$part" 2>/dev/null; }

# expect_os_on_disk0 [disk]: stage 1 boot files and install markers for that OS disk on disk 0.
expect_os_on_disk0() {
  local n=${1:-1} d f image trans
  d=disk$n
  for f in stage1-vmlinuz stage1-initrd.img image transition options.cfg; do
    disk0_has "$d/$f" || fail "disk 0 has no /$d/$f"
  done
  image=$(disk0_cat "$d/image" | tr -d '\n')
  [ "$image" = "$stage2_image" ] || fail "disk 0 /$d/image is '$image', not $stage2_image"
  trans=$(disk0_cat "$d/transition" | tr -d '\n')
  [ "$trans" = "$transition" ] || fail "disk 0 /$d/transition is '$trans', expected $transition"
  ! disk0_has "$d/stage1.new" || fail "disk 0 still has a temporary stage 1 directory"
}

# A message of the kernel can end up on the same line of the serial port, as "[   16.075771] ...". It is cut off.
probe() { clean | grep -ao "PROBE $1: .*" | tail -n 1 | sed "s/^PROBE $1: //; s/\[ *[0-9]*\.[0-9]*\] .*//"; }
# check_probe <OS name> [net] [disk]: the probe ran in that OS, on the kernel that booted last (that of
# stage 1 after a switch root), with PID 1 from the OS disk, no failed unit, / read-write, and nothing
# left of stage 1. Disk 1 is $dir/disk1, disk 2 is $dir/os2. With "net", the OS also has an address
# of its own DHCP client, and DNS answers.
check_probe() {
  local os=$1 net=${2:-} disk=${3:-1} label kernel
  case $disk in
    1) label=DISK1 ;;
    2) label=DISK2 ;;
    *) fail "check_probe disk must be 1 or 2, not $disk" ;;
  esac
  kernel=$(clean | grep -ao 'Linux version [^ ]*' | tail -n 1)
  kernel=${kernel#Linux version }
  [[ "$(probe os)" = *"$os"* ]] || fail "the probe ran in '$(probe os)', not $os"
  [ "$(probe kernel)" = "$kernel" ] || fail "the kernel is '$(probe kernel)', not $kernel"
  [[ "$(probe pid1)" = "systemd /usr/lib/systemd/systemd, on /: yes, systemd "* ]] || fail "PID 1 is '$(probe pid1)'"
  [ "$(probe state)" = running ] || fail "the system is '$(probe state)', failed: $(probe failed)"
  [[ "$(probe root | tr -s " ")" = "/dev/nvme"*" ext4 $label rw,"* ]] || fail "/ is '$(probe root)'"
  [ "$(probe 'other root')" = none ] || fail "processes in another root: $(probe 'other root')"
  [ "$(probe 'deleted exe')" = 0 ] || fail "processes run a deleted program"
  [ "$(probe hostname)" = "$id" ] || fail "the host name is '$(probe hostname)'"
  if [ "$net" = net ]; then
    [[ "$(probe net)" = 10.0.2.15* ]] || fail "the OS has no address: $(probe net)"
    [ -n "$(probe dns)" ] || fail "DNS does not answer in the OS"
  fi
  echo "PROBE $os: $(probe os) | $(probe kernel) | $(probe pid1) | $(probe state) | failed: $(probe failed) | $(probe root) | $(probe modules)"
  echo "PROBE $os: net: $(probe net) | dns: $(probe dns) | other root: $(probe 'other root') | $(probe lsm)"
  echo "PROBE $os: processes: $(probe processes)"
  echo "PROBE $os: free -m: $(probe free)"
}

# inject_probe [disk]: put the probe on the OS disk, for an image that does not have it. The journal
# of a disk whose instance was turned off is replayed first. Disk 1 is $dir/disk1, disk 2 is $dir/os2.
inject_probe() {
  local disk=${1:-1} target rc=0
  case $disk in
    1) target=$dir/disk1 ;;
    2) target=$dir/os2 ;;
    *) fail "inject_probe disk must be 1 or 2, not $disk" ;;
  esac
  e2fsck -y -E journal_only "$target" > /dev/null 2>&1 || rc=$?
  [ "$rc" -le 1 ] || fail "e2fsck of disk $disk ended with $rc"
  debugfs -w "$target" -f - > /dev/null 2>&1 <<CMDS
rm /usr/local/sbin/probe
write /probe/probe /usr/local/sbin/probe
rm /etc/systemd/system/probe.service
write /probe/probe.service /etc/systemd/system/probe.service
mkdir /etc/systemd/system/multi-user.target.wants
symlink /etc/systemd/system/multi-user.target.wants/probe.service /etc/systemd/system/probe.service
CMDS
  grep -q probe.service <<< "$(debugfs -R 'ls /etc/systemd/system/multi-user.target.wants' "$target" 2>/dev/null)" ||
    fail "cannot put the probe on disk $disk"
}

stage0='Command line: BOOT_IMAGE=/stage0-vmlinuz'
stage1='Command line: BOOT_IMAGE=/disk[12]/stage1-vmlinuz'
switched='switching root to stage 2'
multi_user='Reached target .*Multi-User System'
unreachable='cannot reach the metadata service, S3 or the registry: trying again in 10 seconds'
s3_retry_limit='the metadata service, S3 or the registry was not reachable for 20 seconds'
registry=10.0.2.2:$((9000 + n))  # its own port, so that SLOW and LIMIT are for this instance only

# pair <name> [transition]: give this instance that pair of stage 1 and stage 2.
pair() {
  case $1 in
    rocky10) stage1_image=$registry/stage1-rocky10 stage2_image=$ROCKY-10 os='Rocky Linux 10' ;;
    rocky9) stage1_image=$registry/stage1-rocky9 stage2_image=$ROCKY-9 os='Rocky Linux 9' ;;
    ubuntu) stage1_image=$registry/stage1-ubuntu stage2_image=$UBUNTU os=Ubuntu ;;
    local) stage1_image=$registry/stage1-ubuntu stage2_image=$registry/nokernel os=Ubuntu ;;
  esac
  transition=${2:-switchroot}
  cli instance set "$id" --disk 1 --stage1-image "$stage1_image" --stage2-image "$stage2_image" --transition="$transition"
}

# Use an optional different image for disk 2 to exercise a partial failure.
request_dual_setup() {
  attach_disk2
  pair local
  cli instance set "$id" --disk 2 --stage1-image "$stage1_image" --stage2-image "${1:-$stage2_image}" --transition="$transition"
  rm -f "$switches/$id/rebooted"
  cli workflow setup "$id" --no-wait
  check_fields "$(show)" STATE=12 REQUESTED_BOOT=disk0 DISK1_INSTALL=yes DISK2_INSTALL=yes NEXTBOOT=disk1 SYNC=
  [ -e "$switches/$id/rebooted" ] || fail "workflow setup did not ask EC2 for a reboot"
  [ -e "$s3/instances/$id/disk1/install" ] && [ -e "$s3/instances/$id/disk2/install" ] && [ -e "$s3/instances/$id/disk1/nextboot" ] ||
    fail "workflow setup did not write both install markers and disk1/nextboot"
  [ -e "$s3/instances/$id/boot/disk0" ] || fail "boot/disk0 is not in S3 after workflow setup"
  boot_disk0_body > /dev/null
  [ ! -e "$s3/instances/$id/disk2/nextboot" ] || fail "disk2/nextboot must not be set for setup"
}

# On success both disks are ready and only disk 1 is selected, even after a resume.
check_dual_setup() {
  [ ! -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install is still in S3"
  [ ! -e "$s3/instances/$id/disk2/install" ] || fail "disk2/install is still in S3"
  [ ! -e "$s3/instances/$id/disk1/nextboot" ] || fail "disk1/nextboot is still in S3"
  [ ! -e "$s3/instances/$id/boot/disk0" ] || fail "boot/disk0 is still in S3"
  [ -e "$s3/instances/$id/boot/disk1" ] || fail "boot/disk1 is not in S3"
  on_disk0 grub-disk1 && ! on_disk0 grub-disk2 || fail "GRUB did not select disk 1 alone after installing both disks"
  expect_os_on_disk0 1
  expect_os_on_disk0 2
  check_installation 1
  check_installation 2
  reports runs CURRENT_BOOT=disk0 REQUESTED_BOOT=disk1 DISK1_INSTALL=no DISK2_INSTALL=no NEXTBOOT= \
    "DISK1=$stage2_image" "DISK2=$stage2_image" STATE=3
}

# stage2 <image>: give this instance another stage 2.
stage2() {
  stage2_image=$1
  cli instance set "$id" --stage2-image "$1"
}

# install_in_stage0 [qemu option]...: install on a machine whose next boot is stage 0, with no GRUB marker.
install_in_stage0() {
  orders install
  predicts install
  boot "$@"
  installs
}

# reinstall: install on a machine that runs stage 2. Stage 1 points GRUB at the memory OS and reboots.
reinstall() {
  rm -f "$switches/$id/rebooted"
  refuses "disk 1 runs now, and the install wipes it" instance install "$id" --disk 1 --boot 1 --reboot
  [ ! -e "$switches/$id/rebooted" ] || fail "refused reinstall rebooted the instance"
  predicts stage2
  orders install --yes
  predicts install
  hands_over
  boot
  installs
}

# installs: the memory OS installs disk 1, clears install, points GRUB at disk 1, and reboots.
installs() {
  rebooted "$stage0" "looking up $stage1_image and $stage2_image for disk1" \
    "writing the stage 1 files of $stage1_image to disk1 on disk 0" \
    "wrote the stage 1 files of $stage1_image to disk1 on disk 0" \
    "installing $stage2_image on /dev/nvme" "installed $stage2_image on /dev/nvme" \
    "finished install on disk1: $stage2_image" "recorded installation .* for disk1" "rebooting into stage 1 of disk1"
  check_installation 1
  [ ! -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install is still in S3"
  [ -e "$s3/instances/$id/boot/disk1" ] || fail "boot/disk1 is not in S3"
  [ ! -e "$s3/instances/$id/disk1/nextboot" ] || fail "disk1/nextboot is still in S3"
  [ ! -e "$s3/instances/$id/boot/disk0" ] || fail "boot/disk0 is still in S3"
  on_disk0 grub-disk1 || fail "disk 0 has no grub-disk1 marker"
  on_disk0 grub-disk2 && fail "disk 0 still has grub-disk2"
  ! on_disk0 stage0.true && ! on_disk0 stage1-vmlinuz || fail "disk 0 still has the old layout"
  expect_os_on_disk0 1
  reports runs CURRENT_BOOT=disk0 REQUESTED_BOOT=disk1 DISK1_INSTALL=no NEXTBOOT= "DISK1=$stage2_image" STATE=3
}

# to_stage2 [pattern]...: boot stage 1, which boots stage 2 by switch root, up to the probe.
to_stage2() {
  predicts stage2
  inject_probe
  boot
  expect "$stage1" "booting stage 2, $stage2_image, by switchroot" "$@" "$switched" "Welcome to .*$os" "$multi_user" "PROBE done"
  refuse "$stage0"
  on_disk0 grub-disk1 || fail "disk 0 lost grub-disk1 before stage 2 ran"
  expect_os_on_disk0 1
  [ -e "$s3/instances/$id/boot/disk1" ] || fail "boot/disk1 is not in S3 after stage 2 ran"
  reports starts CURRENT_BOOT=disk1 REQUESTED_BOOT=disk1 "DISK1=$stage2_image"
  check_probe "$os" net
}

# hands_over [line before handover]: boot stage 1, which points GRUB at the memory OS and reboots.
hands_over() {
  boot
  rebooted "$stage1" "$@" "handing over to stage 0: rebooting"
  ! on_disk0 grub-disk1 && ! on_disk0 grub-disk2 || fail "GRUB still points at an OS after handover"
  ! disk0_has note || fail "handover left /note on disk 0"
}

# holds: boot the memory OS, which stays because of hold and touches no disk.
holds() {
  predicts hold
  boot
  expect "$stage0" "hold is in S3: staying in the memory OS without touching any disk" "Reached target multi-user.target"
  refuse "installing"
  reports stays CURRENT_BOOT=disk0 REQUESTED_BOOT=disk0 "hold is in S3: staying in the memory OS without touching any disk"
}

# Hold leaves the installed OS intact. Once stage 1 selects the memory OS, disk 0 must also stay unchanged.
hold_installed() {
  local pair=$1 shown sum0 sum1
  orders hold
  grep -Eq '^hold [^[:space:]]+$' "$s3/instances/$id/hold" || fail "hold has no token"
  predicts hold
  shown=$(show)
  check_fields "$shown" HOLD=yes "SYNC=needs a reboot"
  sum1=$(sha256sum < "$dir/disk1")
  hands_over "hold is in S3"
  sum0=$(sha256sum < "$dir/disk0")
  holds
  [ "$(sha256sum < "$dir/disk1")" = "$sum1" ] || fail "disk 1 changed with hold"
  [ "$(sha256sum < "$dir/disk0")" = "$sum0" ] || fail "disk 0 changed during the memory OS hold"
  [ -e "$s3/instances/$id/boot/disk1" ] || fail "boot/disk1 is not in S3 during hold"
  ! on_disk0 grub-disk1 && ! on_disk0 grub-disk2 || fail "the memory OS hold must not set a GRUB marker"
  ! disk0_has note || fail "the memory OS hold must not leave /note on disk 0"
  reports stays CURRENT_BOOT=disk0 REQUESTED_BOOT=disk0 "DISK1=$stage2_image" DISK2= HOLD=yes "SYNC=in sync"
  echo "PASS: hold the $pair pair on an installed machine: stage 1 hands over, the memory OS holds, boot/disk1 stays in S3, disk 1 stays byte-identical"
}

# stays <pattern>...: the memory OS reports the failure on the console and in status.
stays() {
  expect "$stage0" "$@" "FAILED, staying in the memory OS" "Reached target multi-user.target"
  reports stays CURRENT_BOOT=disk0 "$@" "FAILED, staying in the memory OS"
}

# keep_disks: remember both disks. same_disks <why>: they are still byte-identical.
keep_disks() { sum0=$(sha256sum < "$dir/disk0") sum1=$(sha256sum < "$dir/disk1"); }
same_disks() {
  [ "$(sha256sum < "$dir/disk0")" = "$sum0" ] && [ "$(sha256sum < "$dir/disk1")" = "$sum1" ] || fail "a disk changed: $1"
}
# The memory OS mounts disk 0 even on failure. Check its boot files and all of disk 1.
keep_install_disks() { sum1=$(sha256sum < "$dir/disk1"); }
unchanged_install_disks() {
  [ "$(sha256sum < "$dir/disk1")" = "$sum1" ] || fail "disk 1 changed: $1"
  if [ "${2:-}" = installed ]; then
    expect_os_on_disk0 1
    ! on_disk0 grub-disk1 && ! on_disk0 grub-disk2 || fail "GRUB points at an OS: $1"
  else
    empty_boot_areas
  fi
}

# The product image stays as it is. Only the test's copy of the GRUB file points at the fakes.
cp --sparse=always /out/disk.raw "$dir/disk0"
truncate -s 4G "$dir/disk1"
debugfs -R "dump /grub/grub.cfg $dir/grub.cfg" "$part" 2>/dev/null
env="systemd.setenv=AWS_EC2_METADATA_SERVICE_ENDPOINT=http://10.0.2.2:$((9000 + n))"
env+=" systemd.setenv=AWS_ENDPOINT_URL_S3=http://10.0.2.2:$((9000 + n))"
case $1 in
  17-unreachable|21-switch-refused) env+=" systemd.setenv=EC2_INSTALL_BOOT_RETRY_SECONDS=20" ;;
esac
sed -i "/^set common=/s|kho=off|& $env|" "$dir/grub.cfg"
[ "$1" != 11-memory ] || sed -i 's|initrd /stage0-initrd.img|& /memwatch.img|' "$dir/grub.cfg"
if [ "$1" = 21-switch-refused ]; then
  sed -i '/linux \/disk[12]\/stage1-vmlinuz/s|$| rd.systemd.mask=ec2-install-boot-switch-root.target|' "$dir/grub.cfg"
fi
debugfs -w "$part" -f - > /dev/null 2>&1 <<CMDS
rm /grub/grub.cfg
write $dir/grub.cfg /grub/grub.cfg
write /tmp/memwatch.img /memwatch.img
CMDS
grub_on_disk=$(debugfs -R 'cat /grub/grub.cfg' "$part" 2>/dev/null)
grep '^set common=' <<< "$grub_on_disk" | grep -qF "kho=off $env" || fail "cannot edit the common GRUB options"
[ "$(grep -cF "$env" <<< "$grub_on_disk")" = 1 ] || fail "fake endpoints must appear once"
[ "$(grep -c '^[[:space:]]*linux .* \$common' <<< "$grub_on_disk")" = 3 ] || fail "all three kernels must use the fake endpoints"
# Mounting ext4 updates disk 0 metadata even when no OS files change.
empty_boot_areas() {
  local d files
  ! on_disk0 grub-disk1 && ! on_disk0 grub-disk2 || fail "disk 0 has a GRUB marker"
  for d in disk1 disk2; do
    files=$(debugfs -R "ls -p /$d" "$part" 2>/dev/null | cut -d/ -f6 | xargs)
    [ "$files" = '. ..' ] || fail "disk 0 /$d should be empty: $files"
  done
}

empty_boot_areas

# data_disk <file> [mkfs.ext4 option]...: a 1 GB disk with an ext4 filesystem that holds the file /marker
data_disk() {
  local file=$1
  shift
  mkdir -p "$dir/data"
  echo "the data" > "$dir/data/marker"
  rm -f "$file"
  truncate -s 1G "$file"
  # The same ext4 features as the install, so that Rocky 9 can check it too.
  mkfs.ext4 -q -O ^orphan_file,^metadata_csum_seed -d "$dir/data" "$@" "$file"
}

# script <name> <command>: put a script into S3 that says that it runs, and then runs the command. All cases
# share the bucket, so the names have the number of the instance in them.
script() {
  printf '#!/bin/sh\necho "SCRIPT %s runs as $(id -un)"\n%s\n' "$1" "$2" > "$dir/script"
  cli script set "$1" "$dir/script" --yes
}
built_in='exec /usr/local/lib/ec2-install-boot/boot.sh --built-in'

# pair_case <pair>: install the pair on a new machine, boot it, and check that stage 2 runs on the
# kernel of stage 1, which is its own: no modules had to be copied.
pair_case() {
  pair "$1"
  install_in_stage0
  to_stage2
  refuse "copied the modules"
  echo "PASS: install the $1 pair: disk 0 holds stage 1 for disk 1, disk 1 installed, install cleared, GRUB on disk 1, stage 1 switches root to $os on its kernel $(probe kernel)"
  hold_installed "$1"
}

memwatch() {  # memwatch <from> <to>: the lowest MemAvailable in kB between two lines of the log
  # Other output can cut into a line of the console, so only a whole "MEMWATCH MemAvailable: <number> kB" counts.
  clean | awk -v from="$1" -v to="$2" 'index($0, from) {on = 1}
    on && match($0, /MEMWATCH MemAvailable: +[0-9]+ kB/) {v = substr($0, RSTART + 22, RLENGTH - 25) + 0; if (min == "" || v < min) min = v}
    on && index($0, to) {exit} END {print min}'
}

case $1 in
  1-fresh)
    predicts memory
    boot
    # QEMU cannot reach 169.254.169.123, so timesyncd says it timed out.
    wait_log 'systemd-timesyncd.* 169\.254\.169\.123:123'
    expect "$stage0" "nothing to do in S3: staying in the memory OS" "Reached target multi-user.target"
    in_order "Reached target network-online.target" "Started amazon-ssm-agent.service" ||
      fail "the SSM agent started before the network was there"
    ! on_disk0 grub-disk1 && ! on_disk0 grub-disk2 || fail "a fresh disk 0 must not select an OS in GRUB"
    ! disk0_has disk1/image || fail "disk 0 must not have an installed image name yet"
    for mark in boot/disk{0,1,2} disk{1,2}/{install,nextboot} hold; do
      [ ! -e "$s3/instances/$id/$mark" ] || fail "$mark must not be in S3 on a fresh instance"
    done
    reports stays REQUESTED_BOOT=disk0 CURRENT_BOOT=disk0 "nothing to do in S3: staying in the memory OS"
    grep -qx "STATUS_COMMIT=$(/out/ec2-install-boot version)" <<< "$(show)" ||
      fail "the status has another commit than the CLI: $(show)"
    echo "PASS: a new disk 0 and no boot request in S3: the memory OS stays, says so on the console and in status, and asks 169.254.169.123 for the time"
    ;;
  2a-rocky10) pair_case rocky10 ;;
  2b-ubuntu) pair_case ubuntu ;;
  2c-rocky9) pair_case rocky9 ;;
  3-reboot)
    # Beside the blank disk 1 there is a disk with a filesystem labelled PERSISTENT. It is not disk 1.
    data_disk "$dir/disk2" -L PERSISTENT
    disk2=(-drive "file=$dir/disk2,if=none,id=d2,format=raw" -device "nvme,drive=d2,serial=disk2")
    pair local
    install_in_stage0 "${disk2[@]}"
    grep -q "the filesystem labelled PERSISTENT on /dev/nvme[0-9]n1 will be mounted on /data" "$log" || fail "no PERSISTENT"
    inject_probe
    boot "${disk2[@]}"
    expect "$stage1" "copied the modules of the kernel" "$switched" "PROBE done"
    check_probe Ubuntu net
    reports starts CURRENT_BOOT=disk1 REQUESTED_BOOT=disk1 "DISK1=$stage2_image"
    [ "$(probe data)" = "PERSISTENT the data" ] || fail "/data is '$(probe data)'"
    [[ "$(probe fstab)" = *"LABEL=PERSISTENT /data ext4 defaults,nofail 0 2;"* ]] || fail "fstab: $(probe fstab)"
    echo "PASS: a stage 2 without modules of its own gets those of stage 1, and mounts the PERSISTENT filesystem on /data"
    orders reboot
    boot "${disk2[@]}"
    expect "$stage1" "booting stage 2, $stage2_image, by switchroot" "$switched" "PROBE done"
    refuse "$stage0"
    refuse "copied the modules"
    check_probe Ubuntu net
    reports starts CURRENT_BOOT=disk1 REQUESTED_BOOT=disk1 "DISK1=$stage2_image"
    [ "$(probe data)" = "PERSISTENT the data" ] || fail "/data is '$(probe data)'"
    echo "PASS: the reboot of an installed machine: stage 1, then stage 2. Stage 0 never runs. /data keeps its file"
    ;;
  4-hold)
    pair local
    install_in_stage0
    to_stage2
    hold_installed local
    orders clear-hold
    predicts stage2
    boot
    rebooted "$stage0" "rebooting into stage 1 of disk1"
    to_stage2
    echo "PASS: clear-hold --reboot: the memory OS points GRUB at disk 1, stage 1 boots stage 2 again"
    ;;
  5-reinstall)
    pair rocky10
    install_in_stage0
    to_stage2
    pair ubuntu
    reinstall
    to_stage2
    echo "PASS: install --yes on a machine that runs Rocky Linux 10: stage 1 hands over, the memory OS installs both stages, it ends in Ubuntu"
    ;;
  6-blue-green)
    # Blue-green: disk 1 Ubuntu, disk 2 Rocky Linux 10, PERSISTENT /data on every boot, workflow CLI.
    data_disk "$dir/persistent" -L PERSISTENT
    check_color() {
      local cmdline
      cmdline=" $(probe cmdline) "
      [[ $cmdline = *" eib.disk=$1 "* && $cmdline = *" eib.test=$2 "* && $cmdline != *" eib.test=$3 "* ]] ||
        fail "wrong kernel options for disk $1: $cmdline"
      [ "$(probe data)" = "PERSISTENT the data" ] || fail "/data on disk $1 is '$(probe data)'"
    }

    pair local
    cli instance set "$id" --disk 1 --kernel-options eib.test=blue
    install_in_stage0
    to_stage2
    check_color 1 blue green
    sum_disk1=$(sha256sum < "$dir/disk1")
    s2_disk1=$stage2_image

    attach_disk2
    s1_disk2=$registry/stage1-rocky10 s2_disk2=$ROCKY-10
    cli instance set "$id" --disk 2 --stage1-image "$s1_disk2" --stage2-image "$s2_disk2" --kernel-options eib.test=green
    rm -f "$switches/$id/rebooted"
    cli workflow deploy "$id" --no-wait
    shown=$(show)
    check_fields "$shown" STATE=10 REQUESTED_BOOT=disk0 DISK1_INSTALL=no DISK2_INSTALL=yes NEXTBOOT=disk2 \
      "SYNC=needs a reboot"
    [ -e "$switches/$id/rebooted" ] || fail "workflow deploy did not ask EC2 for a reboot"
    [ -e "$s3/instances/$id/disk2/install" ] && [ -e "$s3/instances/$id/disk2/nextboot" ] || fail "disk2 install is not in S3"
    [ -e "$s3/instances/$id/boot/disk0" ] || fail "boot/disk0 is not in S3"
    [ ! -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install must not be set"

    hands_over
    boot
    rebooted "$stage0" "looking up $s1_disk2 and $s2_disk2 for disk2" \
      "writing the stage 1 files of $s1_disk2 to disk2 on disk 0" \
      "wrote the stage 1 files of $s1_disk2 to disk2 on disk 0" \
      "installing $s2_disk2 on /dev/nvme" "installed $s2_disk2 on /dev/nvme" \
      "finished install on disk2: $s2_disk2" "rebooting into stage 1 of disk2"
    refuse "installing $s2_disk1"
    reports runs STATE=4 CURRENT_BOOT=disk0 REQUESTED_BOOT=disk2 DISK2_INSTALL=no NEXTBOOT= "DISK1=$s2_disk1" "DISK2=$s2_disk2"
    on_disk0 grub-disk2 && ! on_disk0 grub-disk1 || fail "GRUB did not select disk 2 alone"
    stage2_image=$s2_disk2 expect_os_on_disk0 2

    inject_probe 2
    boot
    expect 'Command line: BOOT_IMAGE=/disk2/stage1-vmlinuz' "booting stage 2, $s2_disk2, by switchroot" \
      "$switched" "Welcome to .*Rocky Linux 10" "$multi_user" "PROBE done"
    refuse "$stage0"
    check_probe "Rocky Linux 10" net 2
    check_color 2 green blue
    reports starts CURRENT_BOOT=disk2 REQUESTED_BOOT=disk2 "DISK1=$s2_disk1" "DISK2=$s2_disk2"

    rm -f "$switches/$id/rebooted"
    cli workflow boot "$id" --disk 1 --no-wait
    shown=$(show)
    check_fields "$shown" STATE=3 REQUESTED_BOOT=disk1 DISK1_INSTALL=no DISK2_INSTALL=no "SYNC=needs a reboot"
    [ -e "$switches/$id/rebooted" ] || fail "workflow boot did not ask EC2 for a reboot"
    [ -e "$s3/instances/$id/boot/disk1" ] || fail "boot/disk1 is not in S3"
    boot
    rebooted 'Command line: BOOT_IMAGE=/disk2/stage1-vmlinuz' "S3 asks for disk1: rebooting so GRUB starts stage 1 of disk1"
    refuse "$stage0"
    refuse "installing"
    on_disk0 grub-disk1 && ! on_disk0 grub-disk2 || fail "GRUB did not select disk 1 alone"
    # Check before booting the read-write OS. Its own boot changes the filesystem.
    [ "$(sha256sum < "$dir/disk1")" = "$sum_disk1" ] || fail "disk 1 changed during the disk 2 deployment"
    expect_os_on_disk0 1
    boot
    expect 'Command line: BOOT_IMAGE=/disk1/stage1-vmlinuz' "booting stage 2, $s2_disk1, by switchroot" \
      "$switched" "Welcome to .*Ubuntu" "$multi_user" "PROBE done"
    refuse "$stage0"
    check_probe Ubuntu net 1
    check_color 1 blue green
    reports starts CURRENT_BOOT=disk1 REQUESTED_BOOT=disk1 "DISK1=$s2_disk1" "DISK2=$s2_disk2"
    echo "PASS: workflow deploy picks disk 2, installs only OS 2, boots it, then workflow boot rolls back to OS 1 without the memory OS or a reinstall"
    ;;
  7-corrupt)
    pair local
    install_in_stage0
    debugfs -w -R 'unlink /usr' "$dir/disk1" > /dev/null 2>&1
    predicts stage2
    boot
    reason="the OS on disk1 has no init: /sbin/init is missing"
    rebooted "$stage1" "$reason" "handing over to stage 0 because $reason"
    [[ "$(disk0_cat note)" = "$reason"* ]] || fail "wrong reason in /note: $(disk0_cat note)"
    ! on_disk0 grub-disk1 && ! on_disk0 grub-disk2 || fail "GRUB still points at an OS after handover"
    boot
    expect "$stage0" "stage 1 could not start its OS: $reason.*Staying in the memory OS once" "Reached target multi-user.target"
    ! disk0_has note || fail "the recovery note was not consumed"
    reports stays CURRENT_BOOT=disk0 REQUESTED_BOOT=disk1 "stage 1 could not start its OS: $reason"
    refuse "$stage1"
    echo "PASS: corrupt /usr on disk 1 sends the machine back to the memory OS with a one-time explanation"
    install_in_stage0
    to_stage2
    echo "PASS: reinstall after corrupt /usr ends in $os"
    ;;
  8-missing-image)
    own_disk1=instances/$id/disk1/definition.env
    # The operator refuses both requests. Simulate an install marker written by hand.
    cli instance set "$id" --disk 1 --stage2-image "$registry/nokernel"
    refuses "no STAGE1_IMAGE in $own_disk1" instance install "$id" --disk 1 --boot 1
    write_boot_disk0_request
    touch "$s3/instances/$id/disk1/install"
    keep_install_disks
    check_fields "$(show)" STATE=0 REQUESTED_BOOT=disk0 DISK1_INSTALL=yes
    boot
    stays "disk 1 cannot be installed: no STAGE1_IMAGE in $own_disk1.*disk1/install is empty"
    unchanged_install_disks "missing STAGE1_IMAGE"
    [ -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install was deleted"
    echo "PASS: a missing STAGE1_IMAGE and an install without an identity leave the OS disk and boot files untouched"

    # Remove the deliberately invalid request before testing a different registry failure.
    rm "$s3/instances/$id/disk1/install"
    cli instance set "$id" --disk 1 --stage1-image "$registry/stage1-ubuntu" --stage2-image "$registry/gone"
    refuses "the registry does not give the image $registry/gone" instance install "$id" --disk 1 --boot 1
    write_install 1 "$registry/gone"
    check_fields "$(show)" STATE=5 REQUESTED_BOOT=disk0 DISK1_INSTALL=yes
    boot
    stays "looking up $registry/gone and $registry/gone for disk1" \
      "the registry does not give the image $registry/gone"
    unchanged_install_disks "missing image"
    [ -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install was deleted"
    echo "PASS: a missing registry image leaves the OS disk and boot files untouched"
    ;;
  9-killed-write)
    pair local
    install_in_stage0
    pair rocky10
    orders install --yes
    hands_over
    # The registry sends slowly, and the instance is killed in the middle of the stage 1 write on disk 0.
    touch "$switches/$id/SLOW"
    boot
    wait_log "writing the stage 1 files of $stage1_image to disk1 on disk 0"
    sleep 15
    kill -KILL "$qemu"
    wait "$qemu" 2>/dev/null || true
    qemu=
    refuse "wrote the stage 1 files"
    ! disk0_has disk1/image || fail "disk 0 still has the completion marker for disk 1"
    [ ! -e "$s3/instances/$id/disk1/installed.json" ] || fail "S3 still has the record of the OS that is being replaced"
    ! on_disk0 grub-disk1 && ! on_disk0 grub-disk2 || fail "GRUB would boot an interrupted install"
    [ -e "$s3/instances/$id/disk1/nextboot" ] || fail "disk1/nextboot was deleted"
    [ -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install was deleted"
    rm "$switches/$id/SLOW"
    boot
    installs
    to_stage2
    echo "PASS: a kill during the stage 1 write leaves install in S3 and no completion marker; the memory OS finishes the install and boots $os"
    ;;
  10-kexec)
    # Stage 1 of Rocky Linux 10 and stage 2 Ubuntu: the kernels differ, so the transition is kexec.
    pair rocky10 kexec
    stage2 "$UBUNTU"
    kopts='eib.test=kexec eib.color=blue'
    cli instance set "$id" --disk 1 --kernel-options "$kopts"
    install_in_stage0
    predicts stage2
    inject_probe
    boot
    expect "$stage1" "booting stage 2, $stage2_image, by kexec" "kexec_core: Starting new kernel" \
      "Command line: root=LABEL=DISK1 ro console=ttyS0 selinux=0 systemd.tty.term.console=dumb $kopts" \
      "Welcome to .*Ubuntu" "PROBE done"
    refuse "$switched"
    grep -a 'Command line: BOOT_IMAGE=/disk1/stage1-vmlinuz' "$log" | grep -F -- "eib.disk=1 $kopts" > /dev/null ||
      fail "stage 1 GRUB command line missing disk 1 kernel options"
    cmdline=" $(probe cmdline) "
    [[ $cmdline = *" $kopts "* && $cmdline = *" systemd.tty.term.console=dumb "* ]] ||
      fail "stage 2 kexec cmdline missing options or dumb: $cmdline"
    check_probe Ubuntu net
    on_disk0 grub-disk1 || fail "disk 0 lost grub-disk1 before stage 2 ran"
    expect_os_on_disk0 1
    [ -e "$s3/instances/$id/boot/disk1" ] || fail "boot/disk1 is not in S3 after stage 2 ran"
    reports starts CURRENT_BOOT=disk1 REQUESTED_BOOT=disk1 "DISK1=$stage2_image"
    first=$(clean | grep -ao 'Linux version [^ ]*' | head -n 1)
    [ "${first#Linux version }" != "$(probe kernel)" ] || fail "the kernel did not change"
    echo "PASS: TRANSITION=kexec: kernel options reach stage 1 and kexec, stage 1 on ${first#Linux version } loads the kernel of stage 2, $(probe kernel), and Ubuntu runs on DISK1"
    ;;
  11-memory)
    # Stage 2 is nokernel with 3 GB of random data more: more than the RAM of the instance.
    rm "$dir/disk1"
    truncate -s 8G "$dir/disk1"
    pair local
    stage2 "$registry/big"
    install_in_stage0
    total=$(clean | grep -ao 'Memory: [0-9]*K/[0-9]*K available' | head -n 1)
    echo "MEMORY: $total. Lowest MemAvailable before the stage 1 write:" \
      "$(memwatch "$stage0" 'writing the stage 1 files') kB, during the stage 1 write: $(memwatch 'writing the stage 1 files' 'wrote the stage 1 files') kB," \
      "during the install of stage 2: $(memwatch 'installing ' "installed $stage2_image") kB"
    to_stage2
    echo "PASS: an image of more than 3 GB, more than the RAM, installs and boots"
    # A disk 1 of 2 GB is too small.
    rm "$dir/disk1"
    truncate -s 2G "$dir/disk1"
    orders install --yes
    hands_over
    boot
    # Thousands of tar errors delay the journal's copy of the lines of boot.sh on the console, so
    # multi-user.target can come before them.
    wait_log "Reached target multi-user.target"
    expect "$stage0" "installing $stage2_image" "disk 1 (/dev/nvme[0-9]n1) is too small for $stage2_image" \
      "FAILED, staying in the memory OS"
    ! disk0_has disk1/image || fail "disk 0 has disk1/image after a failed reinstall"
    ! on_disk0 grub-disk1 && ! on_disk0 grub-disk2 || fail "GRUB selected an OS after a failed reinstall"
    [ -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install was deleted"
    [ -e "$s3/instances/$id/disk1/nextboot" ] || fail "disk1/nextboot was deleted"
    reports stays CURRENT_BOOT=disk0 REQUESTED_BOOT=disk0 DISK1= DISK1_INSTALL=yes NEXTBOOT=disk1 "disk 1 (/dev/nvme[0-9]n1) is too small for $stage2_image"
    echo "PASS: an image larger than disk 1 fails and says that disk 1 is too small"
    ;;
  12-free)
    pair local
    # After the request the registry answers as Docker Hub does when the pull limit is used up.
    orders install
    touch "$switches/$id/LIMIT"
    refuses "429" instance install "$id" --disk 1 --boot 1 --yes
    predicts install
    boot
    wait_log "status code 429"
    wait_log "$unreachable"
    refuse "writing the stage 1 files"
    rm "$switches/$id/LIMIT"
    installs
    in_order "$stage0" "status code 429" "$unreachable" "looking up" || fail "the log has no '$missing' after the 429 retry"
    refuse "FAILED"
    echo "PASS: a pull limit that is used up: stage 0 writes nothing, tries again, and installs when the registry answers"
    to_stage2
    for mark in disk1/install disk1/nextboot boot/disk0; do
      [ ! -e "$s3/instances/$id/$mark" ] || fail "$mark is still in S3 after the install finished"
    done
    [ -e "$s3/instances/$id/boot/disk1" ] || fail "boot/disk1 is not in S3 after stage 2 ran"
    read -r _ total _ used _ free _ available _ <<< "$(probe free)"
    [ "$available" -gt $((total * 80 / 100)) ] || fail "only $available of $total MB are available: $(probe free)"
    echo "PASS: free -m in stage 2 after the switch root, on 2048 MB of RAM: $(probe free). Stage 1 is gone from RAM"
    ;;
  13-scripts)
    # Keep the OS and its boot files untouched, with the install still pending.
    first=10-first-$n.sh install=50-install-$n.sh last=90-last-$n.sh two=20-stage2-$n.sh
    script "$first" true
    script "$install" "$built_in"
    script "$last" true
    script "$two" true
    pair local
    cli instance set "$id" --stage0-scripts "$last,$install,$first" --stage2-scripts "$two"
    orders install
    keep_disks
    orders hold
    holds
    refuse SCRIPT
    same_disks "hold with STAGE0_SCRIPTS"
    cli instance clear-hold "$id" --yes
    echo "PASS: hold wins over STAGE0_SCRIPTS: no script runs, and both disks stay byte-identical"
    # The CLI refuses to delete a referenced script. Simulate each missing object
    # separately. The memory OS must reject it before lookup or script execution.
    for missing_script in "$two" "$last"; do
      rm "$s3/scripts/$missing_script"
      shown=$(show)
      check_fields "$shown" STATE=0 REQUESTED_BOOT=disk0 DISK1_INSTALL=yes NEXTBOOT=disk1
      grep -Fq "scripts/$missing_script does not exist" <<< "$shown" ||
        fail "instance show did not identify the missing script: $shown"
      boot
      stays "disk 1 cannot be installed: .*scripts/$missing_script does not exist"
      refuse "looking up"
      refuse "running scripts/"
      refuse "SCRIPT .* runs as root"
      unchanged_install_disks "missing $missing_script"
      [ -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install was deleted"
      script "$missing_script" true
      predicts install
      echo "PASS: missing $missing_script stops installation before any script runs or OS files change"
    done
    # systemd mostly ends boot.sh before it can look if the script rebooted the machine.
    script "$first" "systemctl reboot"
    cli instance set "$id" --stage0-scripts "$first,$install"
    boot
    rebooted "$stage0" "running scripts/$first for disk1" "SCRIPT $first runs as root"
    refuse "running scripts/$install"
    unchanged_install_disks "a script rebooted the machine"
    [ -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install was deleted after a script reboot"
    echo "PASS: a stage 0 script that reboots the machine: no script runs after it, and nothing is written"
    script "$first" true
    cli instance set "$id" --stage0-scripts "$first"
    boot
    marker="install on disk1 did not finish: the completion marker is missing"
    expect "$stage0" "looking up $stage1_image and $stage2_image for disk1" "running scripts/$first for disk1" \
      "SCRIPT $first runs as root" "$marker" "FAILED, staying in the memory OS" "Reached target multi-user.target"
    refuse "writing the stage 1 files"
    unchanged_install_disks "no script called the built-in flow"
    [ -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install was deleted"
    reports stays CURRENT_BOOT=disk0 REQUESTED_BOOT=disk0 "SCRIPT $first runs as root" "$marker"
    echo "PASS: no script calls the built-in flow: nothing is installed, install stays in S3, and status names the missing completion marker"
    ;;
  19-scripts-install)
    # The lists are not in the order in which the scripts run.
    first=10-first-$n.sh install=50-install-$n.sh last=90-last-$n.sh one=10-stage2-$n.sh two=20-stage2-$n.sh
    script "$install" "echo EIB_DISK=\$EIB_DISK
$built_in"
    for s in "$first" "$last" "$one" "$two"; do script "$s" true; done
    pair local
    cli instance set "$id" --stage0-scripts "$last,$install,$first" --stage2-scripts "$two,$one"
    orders install
    predicts install
    boot
    installs
    in_order "looking up $stage1_image and $stage2_image for disk1" "running scripts/$first for disk1" "SCRIPT $first runs as root" \
      "running scripts/$install for disk1" "SCRIPT $install runs as root" "EIB_DISK=1" "installed $stage2_image" \
      "running scripts/$last for disk1" "SCRIPT $last runs as root" "rebooting into stage 1 of disk1" ||
      fail "the log has no '$missing' after the patterns before it"
    [ "$(clean | grep -ac 'SCRIPT .* runs as')" = 3 ] || fail "each of the three scripts must run once"
    echo "PASS: STAGE0_SCRIPTS run once, as root, sorted by name. Lookup is before the scripts. One calls the built-in flow with EIB_DISK=1, which installs, and the reboot comes after the last one"
    # The image nokernel has an older file in this directory.
    files=$(debugfs -R 'ls -l /etc/ec2-install-boot/stage2.d' "$dir/disk1" 2> /dev/null | awk '$2 ~ /^100/ {print $2, $4, $NF}' | sort)
    [ "$files" = "100755 0 $one"$'\n'"100755 0 $two" ] || fail "stage2.d on disk 1 has: $files"
    for s in "$one" "$two"; do
      cmp "$s3/scripts/$s" <(debugfs -R "cat /etc/ec2-install-boot/stage2.d/$s" "$dir/disk1" 2> /dev/null) || fail "$s on disk 1 is another file"
    done
    echo "PASS: an install puts the two STAGE2_SCRIPTS on disk 1 with mode 0755, and nothing else is in their directory"
    to_stage2
    refuse SCRIPT
    echo "PASS: a stage 2 image without a unit for STAGE2_SCRIPTS boots, and no script runs"
    # The published image has that unit.
    pair ubuntu
    cli instance set "$id" --stage0-scripts=
    reinstall
    predicts stage2
    boot
    expect "$stage1" "$switched" "SCRIPT $one runs as root" "SCRIPT $two runs as root"
    [ "$(clean | grep -ac 'SCRIPT .* runs as')" = 2 ] || fail "each of the two scripts must run once"
    # If stage 1 had the unit too, it would say there that it skips it.
    before=$(clean | sed "/$switched/,\$d")
    [[ $before != *stage2.d* ]] || fail "stage 1 has the unit that runs the scripts"
    echo "PASS: STAGE2_SCRIPTS go from S3 to disk 1, and stage 2 runs them once, as root, sorted by name. Stage 1 has nothing that runs them"
    ;;
  20-no-data)
    # Disk 1 has an older filesystem labelled DISK1. The registry has both images, and at first it sends no stage 2 data.
    data_disk "$dir/disk1" -L DISK1
    keep_install_disks
    pair local
    orders install
    touch "$switches/$id/NO-DATA"
    predicts install
    boot
    wait_log "wrote the stage 1 files of $stage1_image to disk1 on disk 0"
    wait_log "installing $stage2_image on /dev/nvme"
    wait_log "$unreachable"
    [ "$(sha256sum < "$dir/disk1")" = "$sum1" ] ||
      fail "disk 1 was written before the first bytes of the stage 2 image arrived"
    rm "$switches/$id/NO-DATA"
    installs
    in_order "installing" "$unreachable" "installing" "installed $stage2_image on /dev/nvme" ||
      fail "the log has no '$missing' after the patterns before it"
    echo "PASS: a registry that has the stage 2 image and sends no data: disk 1 stays byte-identical until the pull works, then the memory OS finishes install, sets GRUB on disk 1, and clears disk1/install"
    ;;
  14-no-init)
    failed_install_keeps_request() {
      ! disk0_has disk1/image || fail "disk 0 has disk1/image after a failed install"
      ! on_disk0 grub-disk1 && ! on_disk0 grub-disk2 || fail "GRUB selected an OS after a failed install"
      [ -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install was deleted"
      [ -e "$s3/instances/$id/disk1/nextboot" ] || fail "disk1/nextboot was deleted"
      reports stays CURRENT_BOOT=disk0 REQUESTED_BOOT=disk0 DISK1= DISK1_INSTALL=yes NEXTBOOT=disk1
    }
    pair local
    stage2 "$registry/empty"
    orders install
    predicts install
    boot
    stays "$stage2_image has no init: /sbin/init is missing. Stage 2 needs /sbin/init and /usr/lib/systemd/systemd"
    failed_install_keeps_request
    echo "PASS: a stage 2 without an init: install stays in S3 with nextboot, disk 0 has no completion marker or GRUB OS choice, and status stays"
    pair local kexec
    orders install --yes
    predicts install
    boot
    stays "nokernel cannot be booted by kexec: /boot has no vmlinuz-<version> with an initrd of the same version"
    failed_install_keeps_request
    echo "PASS: TRANSITION=kexec and a stage 2 without a kernel: install stays in S3, disk 0 has no completion marker or GRUB OS choice, and status stays"
    ;;
  15-which-disk)
    pair local
    orders install
    predicts install
    truncate -s 1G "$dir/disk2"
    sum2=$(sha256sum < "$dir/disk2")
    keep_install_disks
    boot -drive "file=$dir/disk2,if=none,id=d2,format=raw" -device nvme,drive=d2,serial=disk2
    stays "cannot tell which disk is disk 1"
    unchanged_install_disks "there are two blank disks"
    [ "$(sha256sum < "$dir/disk2")" = "$sum2" ] || fail "the extra blank disk changed"
    reports stays CURRENT_BOOT=disk0 REQUESTED_BOOT=disk0 DISK1_INSTALL=yes NEXTBOOT=disk1
    echo "PASS: two blank disks without EBS device names: the memory OS refuses to choose one to wipe, OS disks and both boot slots on disk 0 stay untouched"
    ;;
  16-data-disks)
    data_disk "$dir/persistent" -L PERSISTENT
    pair local
    orders install
    # refused <what>: disk 1 has <what> and no label DISK1. The install must leave disk 1, PERSISTENT and boot areas as they are.
    refused() {
      keep_install_disks
      sum_persistent=$(sha256sum < "$dir/persistent")
      predicts install
      boot
      stays "no disk 1 to install on: .*has data and not the label DISK1. It is never wiped."
      unchanged_install_disks "disk 1 has $1"
      [ "$(sha256sum < "$dir/persistent")" = "$sum_persistent" ] || fail "the PERSISTENT disk changed when disk 1 has $1"
      [ -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install was deleted"
      reports stays CURRENT_BOOT=disk0 REQUESTED_BOOT=disk0 DISK1_INSTALL=yes NEXTBOOT=disk1
      echo "PASS: a disk 1 with $1 and without the label DISK1 is refused, and disk 1, PERSISTENT and boot files on disk 0 stay untouched"
    }
    data_disk "$dir/disk1"
    refused "a filesystem"
    [ "$(debugfs -R 'cat /marker' "$dir/disk1" 2>/dev/null)" = "the data" ] ||
      fail "disk 1 filesystem data changed"
    rm "$dir/disk1"
    truncate -s 1G "$dir/disk1"
    echo 'type=83' | sfdisk -q "$dir/disk1"
    refused "only a partition table"
    ;;
  17-unreachable)
    pair local
    # S3 answers 503: the memory OS says so, tries again, and installs when S3 answers again.
    touch "$switches/$id/S3-IS-DOWN"
    orders install
    boot
    wait_log "$unreachable"
    rm "$switches/$id/S3-IS-DOWN"
    installs
    in_order "$stage0" "StatusCode: 503" "$unreachable" "looking up" || fail "the log has no '$missing'"
    refuse "FAILED"
    echo "PASS: S3 answers 503 in the memory OS: it says so, tries again, and installs when S3 answers"
    # S3 answers 503 in stage 1 for longer than the limit: it hands over to the memory OS with no GRUB
    # marker and no note on disk 0.
    touch "$switches/$id/S3-IS-DOWN"
    boot
    rebooted "$stage1" "StatusCode: 503" "$unreachable" "$s3_retry_limit" "handing over to stage 0: rebooting"
    ! on_disk0 grub-disk1 && ! on_disk0 grub-disk2 || fail "GRUB still points at an OS after stage 1 gave up on S3"
    ! disk0_has note || fail "stage 1 left /note on disk 0 after S3 was down"
    echo "PASS: S3 answers 503 in stage 1 for longer than the limit: it hands over to the memory OS with no GRUB marker and no note"
    # Still down: the memory OS keeps trying past the limit and does not reboot. Restore S3 while it runs,
    # then it selects disk 1 and reboots.
    boot
    wait_log "$unreachable"
    retry_lines_at_least 3
    rm "$switches/$id/S3-IS-DOWN"
    rebooted "$stage0" "rebooting into stage 1 of disk1"
    refuse "FAILED"
    echo "PASS: S3 answers 503 in the memory OS for longer than the limit: it keeps trying, then boots stage 1 of disk 1 when S3 answers"
    # The runs status is newer than boot/disk1, so the CLI cannot confirm an OS start and needs --yes before it wipes disk 1.
    refuses "disk 1 may run now, and the install wipes it" instance install "$id" --disk 1 --boot 1 --reboot
    # The registry cannot be reached during an install. Nothing listens on port 9. The CLI refuses such a request,
    # because it cannot look up the digests, so it is written by hand.
    cli instance set "$id" --stage1-image 10.0.2.2:9/nothing --stage2-image 10.0.2.2:9/nothing
    refuses "10.0.2.2:9/nothing" instance install "$id" --disk 1 --boot 1 --yes
    [ ! -e "$s3/instances/$id/disk1/install" ] || fail "the refused install wrote disk1/install"
    rm "$s3/instances/$id/boot/disk1"
    write_boot_disk0_request
    touch "$s3/instances/$id/disk1/nextboot"
    write_install 1 10.0.2.2:9/nothing
    predicts install
    keep_install_disks
    hands_over
    boot
    wait_log "looking up 10.0.2.2:9/nothing"
    wait_log "$unreachable"
    retry_lines_at_least 2
    stop
    in_order "looking up 10.0.2.2:9/nothing" "connection refused" "$unreachable" "looking up 10.0.2.2:9/nothing" ||
      fail "the log has no '$missing' during the registry outage"
    refuse "FAILED"
    refuse "writing the stage 1 files"
    unchanged_install_disks "the registry cannot be reached" installed
    [ -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install was deleted"
    [ -e "$s3/instances/$id/disk1/nextboot" ] || fail "disk1/nextboot was deleted"
    [ -e "$s3/instances/$id/boot/disk0" ] || fail "boot/disk0 is not in S3"
    grep -q 'reboot: Restarting system' "$log" && fail "the memory OS rebooted during a registry outage"
    reports runs CURRENT_BOOT=disk0 REQUESTED_BOOT=disk0 DISK1_INSTALL=yes NEXTBOOT=disk1 "DISK1=$stage2_image" "connection refused"
    echo "PASS: the registry cannot be reached during an install: the memory OS writes nothing, keeps trying, and leaves disk1/install and nextboot in S3"
    ;;
  18-broken-definition)
    pair local
    install_in_stage0
    to_stage2
    echo "PASS: with a valid definition, stage 1 boots the installed OS on disk 1"
    cli definition create case18 --transition switchroot
    cli instance set "$id" --definition case18
    echo "TRANSITION switchroot" > "$s3/definitions/case18/definition.env"
    broken="definitions/case18/definition.env line 1 is not KEY=value"
    refuses "$broken" instance install "$id" --disk 1 --boot 1 --yes
    predicts stage2
    boot
    expect "$stage1" "booting stage 2, $stage2_image, by switchroot" "$switched" "Welcome to .*$os" "$multi_user" "PROBE done"
    refuse "$stage0"
    check_probe "$os" net
    echo "PASS: a broken definition does not stop stage 1 from booting the OS already on disk 1"
    keep_install_disks
    rm -f "$s3/instances/$id/boot/disk1"
    write_boot_disk0_request
    touch "$s3/instances/$id/disk1/nextboot"
    write_install 1 "$stage2_image"
    hands_over
    boot
    stays "disk 1 cannot be installed: $broken"
    unchanged_install_disks "broken definition with install pending" installed
    [ -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install was deleted"
    [ -e "$s3/instances/$id/disk1/nextboot" ] || fail "disk1/nextboot was deleted"
    echo "PASS: a pending install with a broken definition: stage 1 hands over, the memory OS stays and wipes nothing"
    echo "TRANSITION=switchroot" > "$s3/definitions/case18/definition.env"
    orders boot --disk 1
    [ ! -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install is still in S3"
    [ ! -e "$s3/instances/$id/disk1/nextboot" ] || fail "disk1/nextboot is still in S3"
    [ -e "$s3/instances/$id/boot/disk1" ] || fail "boot/disk1 is not in S3"
    predicts stage2
    boot
    rebooted "$stage0" "rebooting into stage 1 of disk1"
    refuse "installing"
    to_stage2
    echo "PASS: the definition is repaired and the pending install is cancelled: the machine boots disk 1 again"
    ;;
  21-switch-refused)
    # Stage 1 only: rd.systemd.mask on the kernel command line hides the switch-root target, so isolate must fail.
    pair local
    install_in_stage0
    predicts stage2
    boot
    reboot_wait=120 rebooted "$stage1" "copied the modules of the kernel" "booting stage 2, $stage2_image, by switchroot" \
      'systemctl.*ec2-install-boot-switch-root[.]target.*\(refused\|masked\)' "systemd refused the switch root" \
      "handing over to stage 0 because systemd refused the switch root: rebooting"
    [ "$(disk0_cat note)" = "systemd refused the switch root" ] || fail "missing refusal note"
    reports runs CURRENT_BOOT=disk0 REQUESTED_BOOT=disk1
    ! on_disk0 grub-disk1 && ! on_disk0 grub-disk2 || fail "GRUB still points at an OS"
    refuse "$switched"
    refuse "PROBE done"
    touch "$switches/$id/S3-IS-DOWN"
    boot
    wait_log "$unreachable"
    retry_lines_at_least 2
    rm "$switches/$id/S3-IS-DOWN"
    expect "$stage0" "$unreachable" "stage 1 could not start its OS: systemd refused the switch root. Staying in the memory OS once" "Reached target multi-user.target"
    ! disk0_has note || fail "the recovery note was not consumed"
    reports stays CURRENT_BOOT=disk0 REQUESTED_BOOT=disk1 "stage 1 could not start its OS: systemd refused the switch root"
    refuse "$stage1"
    echo "PASS: systemd refuses a masked switch-root target: stage 1 hands over with the reason, and the memory OS stays"
    ;;
  22-dual-setup)
    # Workflow setup on a fresh machine with disk 2 attached: both OS disks, boot disk 1, switch, repair hold.
    request_dual_setup

    boot
    rebooted "$stage0" "looking up $stage1_image and $stage2_image for disk1" \
      "looking up $stage1_image and $stage2_image for disk2" \
      "writing the stage 1 files of $stage1_image to disk1 on disk 0" \
      "wrote the stage 1 files of $stage1_image to disk1 on disk 0" \
      "installing $stage2_image on /dev/nvme" "installed $stage2_image on /dev/nvme" \
      "finished install on disk1: $stage2_image" \
      "writing the stage 1 files of $stage1_image to disk2 on disk 0" \
      "wrote the stage 1 files of $stage1_image to disk2 on disk 0" \
      "installing $stage2_image on /dev/nvme" "installed $stage2_image on /dev/nvme" \
      "finished install on disk2: $stage2_image" "rebooting into stage 1 of disk1"
    check_dual_setup

    to_stage2
    sum_disk1=$(sha256sum < "$dir/disk1")
    orders boot --disk 2
    shown=$(show)
    check_fields "$shown" STATE=4 REQUESTED_BOOT=disk2 DISK1_INSTALL=no DISK2_INSTALL=no "SYNC=needs a reboot"
    [ -e "$s3/instances/$id/boot/disk2" ] || fail "boot/disk2 is not in S3"
    boot
    rebooted 'Command line: BOOT_IMAGE=/disk1/stage1-vmlinuz' \
      "S3 asks for disk2: rebooting so GRUB starts stage 1 of disk2"
    refuse "$stage0"
    refuse "installing"
    on_disk0 grub-disk2 && ! on_disk0 grub-disk1 || fail "GRUB did not select disk 2 alone"
    [ "$(sha256sum < "$dir/disk1")" = "$sum_disk1" ] || fail "disk 1 changed during the switch to disk 2"
    expect_os_on_disk0 2
    inject_probe 2
    boot
    expect 'Command line: BOOT_IMAGE=/disk2/stage1-vmlinuz' "booting stage 2, $stage2_image, by switchroot" \
      "$switched" "Welcome to .*Ubuntu" "$multi_user" "PROBE done"
    refuse "$stage0"
    check_probe "$os" net 2
    reports starts CURRENT_BOOT=disk2 REQUESTED_BOOT=disk2 "DISK1=$stage2_image" "DISK2=$stage2_image"

    # Disk 2 has now booted read-write. Compare its contents across repair only.
    sum_os2=$(sha256sum < "$dir/os2")
    rm -f "$switches/$id/rebooted"
    cli workflow repair "$id" --no-wait
    shown=$(show)
    check_fields "$shown" HOLD=yes REQUESTED_BOOT=disk0 "SYNC=needs a reboot"
    [ -e "$switches/$id/rebooted" ] || fail "workflow repair did not ask EC2 for a reboot"
    [ -e "$s3/instances/$id/hold" ] || fail "hold is not in S3 after workflow repair"
    [ -e "$s3/instances/$id/boot/disk2" ] || fail "boot/disk2 is not in S3 before handover"
    hands_over "hold is in S3"
    holds
    [ "$(sha256sum < "$dir/disk1")" = "$sum_disk1" ] || fail "disk 1 changed during repair hold"
    [ "$(sha256sum < "$dir/os2")" = "$sum_os2" ] || fail "disk 2 changed during repair hold"
    [ -e "$s3/instances/$id/boot/disk2" ] || fail "boot/disk2 is not in S3 during hold"
    reports stays CURRENT_BOOT=disk0 REQUESTED_BOOT=disk0 "DISK1=$stage2_image" "DISK2=$stage2_image" HOLD=yes "SYNC=in sync"
    rm -f "$switches/$id/rebooted"
    refuses 'confirmation needed' workflow setup "$id" --no-wait
    [ ! -e "$switches/$id/rebooted" ] || fail "unconfirmed setup rebooted after repair"
    check_fields "$(show)" HOLD=yes DISK1_INSTALL=no DISK2_INSTALL=no NEXTBOOT=
    echo "PASS: workflow setup installs both OS disks in one memory OS boot, boots disk 1, switches to disk 2 without the memory OS, and repair hold leaves both OS disks and boot/disk2 unchanged"
    ;;
  23-partial-install)
    # Workflow setup on both disks, disk 2 has an empty stage 2 image: disk 1 finishes, disk 2 fails. A resume would install the
    # same image again, so a deploy with another image finishes disk 2 only.
    s2_empty=$registry/empty
    no_init="$s2_empty has no init: /sbin/init is missing. Stage 2 needs /sbin/init and /usr/lib/systemd/systemd"
    request_dual_setup "$s2_empty"

    boot
    stays "$no_init"
    in_order "looking up $stage1_image and $stage2_image for disk1" \
      "looking up $stage1_image and $s2_empty for disk2" \
      "writing the stage 1 files of $stage1_image to disk1 on disk 0" \
      "finished install on disk1: $stage2_image" \
      "writing the stage 1 files of $stage1_image to disk2 on disk 0" \
      "installing $s2_empty on /dev/nvme" "$no_init" ||
      fail "the log has no '$missing' after the patterns before it"
    expect_os_on_disk0 1
    ! disk0_has disk2/image || fail "disk 0 has disk2/image after a failed install on disk 2"
    ! on_disk0 grub-disk1 && ! on_disk0 grub-disk2 || fail "GRUB selected an OS after the partial install failure"
    [ -e "$s3/instances/$id/boot/disk0" ] || fail "boot/disk0 is not in S3"
    [ -e "$s3/instances/$id/disk2/install" ] || fail "disk2/install was deleted"
    [ -e "$s3/instances/$id/disk1/nextboot" ] || fail "disk1/nextboot was deleted"
    [ ! -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install is still in S3"
    reports stays STATE=9 CURRENT_BOOT=disk0 REQUESTED_BOOT=disk0 DISK1_INSTALL=no DISK2_INSTALL=yes NEXTBOOT=disk1 \
      "DISK1=$stage2_image" DISK2=

    sum_disk1=$(sha256sum < "$dir/disk1")
    disk0_id_before=$(boot_disk0_body)
    cli instance set "$id" --disk 2 --stage2-image "$stage2_image"
    rm -f "$switches/$id/rebooted"
    request_before=$(< "$s3/instances/$id/disk2/install")
    cli workflow deploy "$id" --disk 2 --boot 1 --yes --no-wait
    [ -e "$switches/$id/rebooted" ] || fail "workflow deploy did not ask EC2 for a reboot"
    [ -e "$s3/instances/$id/disk1/nextboot" ] && [ -e "$s3/instances/$id/boot/disk0" ] ||
      fail "workflow deploy did not write the request for disk 2 alone"
    [ "$(< "$s3/instances/$id/disk2/install")" != "$request_before" ] || fail "workflow deploy kept the old installation"
    disk0_id_after=$(boot_disk0_body)
    [ "$disk0_id_after" != "$disk0_id_before" ] || fail "workflow deploy did not write a new boot/disk0 request id"
    [ ! -e "$s3/instances/$id/disk1/install" ] || fail "workflow deploy wrote disk1/install"

    boot
    rebooted "$stage0" "looking up $stage1_image and $stage2_image for disk2" \
      "writing the stage 1 files of $stage1_image to disk2 on disk 0" \
      "wrote the stage 1 files of $stage1_image to disk2 on disk 0" \
      "installing $stage2_image on /dev/nvme" "installed $stage2_image on /dev/nvme" \
      "finished install on disk2: $stage2_image" "rebooting into stage 1 of disk1"
    refuse "finished install on disk1:"
    check_dual_setup
    [ "$(sha256sum < "$dir/disk1")" = "$sum_disk1" ] || fail "disk 1 changed during the second install on disk 2"
    to_stage2
    echo "PASS: workflow setup with a bad disk 2 image stops after disk 1, state 9 keeps the request, and workflow deploy finishes disk 2 without wiping disk 1"
    ;;
  24-bad-second-image)
    # Workflow setup on both disks, then the image of disk 2 is gone from the registry before the memory OS runs.
    request_dual_setup
    cli instance set "$id" --disk 2 --stage2-image "$registry/gone"
    refuses "disk 2: the registry does not give the image $registry/gone" instance install "$id" --disk 1,2 --boot 1 --yes
    write_install 2 "$registry/gone"
    check_fields "$(show)" STATE=12 REQUESTED_BOOT=disk0 DISK1_INSTALL=yes DISK2_INSTALL=yes NEXTBOOT=disk1 \
      DISK1=unknown DISK2=unknown
    keep_install_disks
    sum_os2=$(sha256sum < "$dir/os2")
    boot
    stays "looking up $stage1_image and $stage2_image for disk1" \
      "looking up $registry/gone and $registry/gone for disk2" \
      "the registry does not give the image $registry/gone"
    refuse "writing the stage 1 files"
    refuse "installing"
    unchanged_install_disks "missing disk 2 registry image"
    [ "$(sha256sum < "$dir/os2")" = "$sum_os2" ] || fail "disk 2 changed: missing disk 2 registry image"
    [ -e "$s3/instances/$id/disk1/install" ] || fail "disk1/install was deleted"
    [ -e "$s3/instances/$id/disk2/install" ] || fail "disk2/install was deleted"
    [ -e "$s3/instances/$id/disk1/nextboot" ] || fail "disk1/nextboot was deleted"
    [ -e "$s3/instances/$id/boot/disk0" ] || fail "boot/disk0 is not in S3"
    [ ! -e "$s3/instances/$id/disk2/nextboot" ] || fail "disk2/nextboot must not be set"
    reports stays STATE=12 CURRENT_BOOT=disk0 REQUESTED_BOOT=disk0 DISK1_INSTALL=yes DISK2_INSTALL=yes NEXTBOOT=disk1 \
      DISK1= DISK2=
    echo "PASS: a missing disk 2 registry image after workflow setup is refused by the CLI, then the memory OS looks up both disks and stays without installing either"
    ;;
  25-missing-os)
    # The CLI knows disk 2 is empty only while the status file is available.
    attach_disk2
    pair local
    install_in_stage0

    rm -f "$switches/$id/rebooted"
    refuses "no installed OS" instance boot "$id" --disk 2 --reboot --yes
    [ ! -e "$switches/$id/rebooted" ] || fail "refused boot disk 2 rebooted the instance"
    [ -e "$s3/instances/$id/boot/disk1" ] || fail "boot/disk1 is not in S3"
    [ ! -e "$s3/instances/$id/boot/disk2" ] || fail "boot/disk2 was written"

    rm "$s3/instances/$id/status"
    keep_install_disks
    sum_os2=$(sha256sum < "$dir/os2")
    before=$(wc -l < "$dir/cli.log")
    orders boot --disk 2
    tail -n "+$((before + 1))" "$dir/cli.log" | grep -q "cannot tell which disks have an OS" ||
      fail "cli.log has no missing-status warning"
    [ -e "$s3/instances/$id/boot/disk2" ] || fail "boot/disk2 is not in S3"
    [ ! -e "$s3/instances/$id/boot/disk1" ] || fail "boot/disk1 is still in S3"

    hands_over "disk2 has no complete OS on disk 0"
    boot
    stays "disk2 has no complete OS"
    unchanged_install_disks "boot disk 2 with no OS on disk 2" installed
    [ "$(sha256sum < "$dir/os2")" = "$sum_os2" ] || fail "disk 2 changed"
    reports stays STATE=0 CURRENT_BOOT=disk0 REQUESTED_BOOT=disk2 "DISK1=$stage2_image" DISK2=
    [ -e "$s3/instances/$id/boot/disk2" ] || fail "boot/disk2 is not in S3"
    echo "PASS: without status the CLI warns about disk 2, stage 1 hands over, and the memory OS stays without changing either OS volume"
    ;;
  26-standby)
    base=$s3/instances/$id
    role=test/app/worker
    pool=$base/unassigned/test/app
    stage1_image=$registry/stage1-ubuntu stage2_image=$registry/nokernel transition=switchroot os=Ubuntu
    boot
    stays "missing membership"
    empty_boot_areas
    [ ! -e "$s3/used/$id" ] && [ ! -e "$base/assigned" ] && [ ! -e "$base/unassigned" ] ||
      fail "the memory OS enrolled itself"

    cli standby enroll "$id" --yes
    [ -e "$switches/$id/rebooted" ] || fail "enrollment did not ask EC2 to reboot"
    rm "$switches/$id/rebooted"
    [ -f "$pool" ] && [ ! -s "$pool" ] && [ ! -e "$s3/used/$id" ] || fail "wrong reservation"
    grep -Eq '^standby [^[:space:]]+$' "$base/hold" || fail "missing standby hold token"
    holds
    cli standby assign "$role" --id "$id" --yes
    [ ! -e "$pool" ] && [ -f "$base/prepare" ] && [ ! -s "$base/prepare" ] ||
      fail "assignment did not replace the pool with preparation"
    # Detect replacement even if a boot recreates an empty object under the same name.
    ownership() {
      stat -c '%n %i %s %y' "$s3/used/$id" "$base/assigned/$role"
    }
    claim=$(ownership) || fail "missing claim or assignment"
    [ ! -s "$s3/used/$id" ] && [ ! -s "$base/assigned/$role" ] || fail "membership markers must be empty"
    check_fields "$(show)" "ROLE=$role" PREPARING=yes
    refuses prepare instance reboot "$id" --yes
    refuses prepare instance boot "$id" --disk 1 --yes
    [ ! -e "$base/disk1/install" ] && [ ! -e "$base/boot/disk1" ] && [ ! -e "$switches/$id/rebooted" ] ||
      fail "a refused request wrote an order or rebooted"
    # One request installs the disk and boots it. The machine leaves prepare to the Go utility.
    cli workflow deploy "$id" --disk 1 --yes --no-wait
    [ -e "$switches/$id/rebooted" ] || fail "first install did not ask EC2 to reboot"
    check_fields "$(show)" STATE=6 NEXTBOOT=disk1 HOLD=no PREPARING=yes
    [ -f "$base/prepare" ] || fail "the first install request removed prepare"
    boot
    installs
    grep -Fq "eib.role=$role" <<< "$(disk0_cat disk1/options.cfg)" || fail "disk 0 lacks the role kernel option"
    [ -f "$base/prepare" ] || fail "the memory OS removed prepare"
    to_stage2
    [[ " $(probe cmdline) " = *" eib.role=$role "* ]] || fail "stage 2 did not receive the role option"

    # The launch pool tag remains visible throughout deployment and rollback.
    attach_disk2
    cli instance install "$id" --disk 2 --boot 2 --reboot --yes
    [ ! -e "$base/prepare" ] || fail "the request after the first install left prepare"
    hands_over
    boot
    rebooted "$stage0" "finished install on disk2: $stage2_image" "rebooting into stage 1 of disk2"
    inject_probe 2
    boot
    expect "$stage1" "$switched" "PROBE done"
    check_probe Ubuntu net 2
    orders boot --disk 1 --yes
    boot
    rebooted 'Command line: BOOT_IMAGE=/disk2/stage1-vmlinuz' "S3 asks for disk1: rebooting"
    boot
    expect 'Command line: BOOT_IMAGE=/disk1/stage1-vmlinuz' "$switched" "PROBE done"
    check_probe Ubuntu net
    [ "$(ownership)" = "$claim" ] && [ ! -e "$pool" ] || fail "rollback changed membership"

    mkdir -p "$base/unassigned/test"
    touch "$pool"
    keep_install_disks
    sum2=$(sha256sum < "$dir/os2")
    refuses "conflicting membership" instance install "$id" --disk 1 --yes
    hands_over "conflicting membership"
    refuse "$switched"
    boot
    stays "conflicting membership"
    orders hold
    holds
    unchanged_install_disks "conflicting membership" installed
    [ "$(sha256sum < "$dir/os2")" = "$sum2" ] || fail "disk 2 changed during recovery"
    [ "$(ownership)" = "$claim" ] && [ -f "$pool" ] && [ -f "$base/boot/disk1" ] &&
      [ ! -e "$base/disk1/install" ] || fail "recovery changed membership or the boot request"
    echo "PASS: explicit enrollment, a first install that boots with one request, rollback with the launch tag, and safe recovery under hold after a membership conflict"
    ;;
esac
