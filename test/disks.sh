#!/bin/bash
# Unit tests for find_os_disk. Stubs only; no real block devices.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
disks_sh=$repo/stage0/rootfs/usr/local/lib/ec2-install-boot/disks.sh
stub_dir=$(mktemp -d)
fix_dir=$stub_dir/fixtures
pass=0
failures=0

cleanup() { rm -rf "$stub_dir"; }
trap cleanup EXIT

die() { echo "die: $*" >&2; exit 1; }

wipefs_file() { echo "$fix_dir/wipefs_$(echo "$1" | tr / _)"; }
ebs_file() { echo "$fix_dir/ebs_$(echo "$1" | tr / _)"; }

write_stubs() {
  mkdir -p "$fix_dir"
  export STUB_DIR=$fix_dir
  cat > "$stub_dir/udevadm" <<'EOF'
#!/bin/bash
[ "$1" = settle ] && exit 0
exit 1
EOF
  cat > "$stub_dir/blkid" <<'EOF'
#!/bin/bash
if [ "$1" = -L ] && [ "$2" = BOOT_CTRL ]; then
  [ -f "$STUB_DIR/blkid_fail" ] && exit 1
  cat "$STUB_DIR/boot_part"
  exit 0
fi
exit 1
EOF
  cat > "$stub_dir/lsblk" <<'EOF'
#!/bin/bash
if [[ "$*" == *PKNAME* ]]; then
  cat "$STUB_DIR/boot_pkname"
  exit 0
fi
if [[ "$*" == *NAME,TYPE,MODEL* ]]; then
  cat "$STUB_DIR/disks"
  exit 0
fi
exit 1
EOF
  cat > "$stub_dir/wipefs" <<'EOF'
#!/bin/bash
disk=${@: -1}
file=$STUB_DIR/wipefs_$(echo "$disk" | tr / _)
fail=$file.fail
[ -f "$fail" ] && exit 1
[ -f "$file" ] && cat "$file"
exit 0
EOF
  cat > "$stub_dir/nvme" <<'EOF'
#!/bin/bash
if [ "$1" = id-ctrl ] && [ "$2" = --raw-binary ]; then
  disk=$3
  key=$(echo "$disk" | tr / _)
  [ -f "$STUB_DIR/nvme_fail_$key" ] && exit 1
  namef="$STUB_DIR/ebs_$key"
  head -c 3072 /dev/zero
  [ ! -f "$STUB_DIR/short_id" ] || exit 0
  name=""
  if [ -s "$namef" ]; then name=$(cat "$namef"); fi
  printf '%-1024s' "$name"
  exit 0
fi
exit 1
EOF
  chmod +x "$stub_dir"/udevadm "$stub_dir"/blkid "$stub_dir"/lsblk "$stub_dir"/wipefs "$stub_dir"/nvme
}

reset_fixture() {
  rm -rf "$fix_dir"
  mkdir -p "$fix_dir"
  echo /dev/nvme0n1p1 > "$fix_dir/boot_part"
  echo /dev/nvme0n1 > "$fix_dir/boot_pkname"
  : > "$fix_dir/disks"
}

set_disks() {
  printf '%s\n' "$@" > "$fix_dir/disks"
}

set_wipefs() {
  local disk=$1 content=$2
  printf '%s' "$content" > "$(wipefs_file "$disk")"
}

set_wipefs_fail() {
  touch "$(wipefs_file "$1").fail"
}

set_ebs() {
  local disk=$1 name=$2
  printf '%s' "$name" > "$(ebs_file "$disk")"
}

set_nvme_fail() {
  touch "$fix_dir/nvme_fail_$(echo "$1" | tr / _)"
}

run_find() {
  local n=$1 expected_rc=${2:-0}
  local out rc
  set +e
  out=$(PATH="$stub_dir:$PATH" bash -c '
    set -euo pipefail
    work=$STUB_DIR
    die() { echo "die: $*" >&2; exit 1; }
    # shellcheck source=/dev/null
    . "'"$disks_sh"'"
    find_os_disk '"$n"'
  ' 2>&1)
  rc=$?
  set -e
  REPLY=$out
  [ "$rc" = "$expected_rc" ] || return 1
}

assert_ok() {
  local name=$1 n=$2 want_dev=$3
  if ! run_find "$n" 0; then
    echo "FAIL: $name expected success got: $REPLY"
    failures=$((failures + 1))
    return
  fi
  if [ "$(echo "$REPLY" | tail -n 1)" != "$want_dev" ]; then
    echo "FAIL: $name expected device $want_dev got: $REPLY"
    failures=$((failures + 1))
    return
  fi
  echo "PASS: $name -> $want_dev"
  pass=$((pass + 1))
}

assert_fail() {
  local name=$1 n=$2 needle=${3:-}
  if run_find "$n" 0; then
    echo "FAIL: $name expected failure got: $REPLY"
    failures=$((failures + 1))
    return
  fi
  if [ -n "$needle" ] && ! grep -Fq "$needle" <<< "$REPLY"; then
    echo "FAIL: $name expected message containing: $needle"
    echo "$REPLY"
    failures=$((failures + 1))
    return
  fi
  echo "PASS: $name fails${needle:+ ($needle)}"
  pass=$((pass + 1))
}

write_stubs

# Label wins
reset_fixture
set_disks '/dev/nvme1n1 disk Amazon Elastic Block Store' \
  '/dev/nvme2n1 disk Amazon Elastic Block Store'
set_wipefs /dev/nvme1n1 $'ext4  DISK1\n'
set_wipefs /dev/nvme2n1 $'ext4  OTHER\n'
assert_ok label_disk1_unique 1 /dev/nvme1n1

reset_fixture
set_disks '/dev/nvme1n1 disk Amazon Elastic Block Store'
set_wipefs /dev/nvme1n1 $'ext4  DISK2\n'
assert_ok label_disk2 2 /dev/nvme1n1

reset_fixture
set_disks '/dev/nvme1n1 disk Amazon Elastic Block Store' \
  '/dev/nvme2n1 disk Amazon Elastic Block Store'
set_wipefs /dev/nvme1n1 $'ext4  DISK1\n'
set_wipefs /dev/nvme2n1 $'ext4  DISK1\n'
assert_fail duplicate_disk1_label 1 'more than one disk has the label DISK1'

# Data disk never used as blank
reset_fixture
set_disks '/dev/nvme1n1 disk Amazon Elastic Block Store'
set_wipefs /dev/nvme1n1 $'ext4  PERSISTENT\n'
assert_fail protected_data_no_label 1 'no disk 1 to install on'

# EBS name on blank disk
reset_fixture
set_disks '/dev/nvme1n1 disk Amazon Elastic Block Store'
set_wipefs /dev/nvme1n1 ''
set_ebs /dev/nvme1n1 /dev/sdb
assert_ok blank_sdb_disk1 1 /dev/nvme1n1

reset_fixture
set_disks '/dev/nvme1n1 disk Amazon Elastic Block Store'
set_wipefs /dev/nvme1n1 ''
set_ebs /dev/nvme1n1 /dev/xvdc
assert_ok blank_xvdc_disk2 2 /dev/nvme1n1

reset_fixture
set_disks '/dev/nvme1n1 disk Amazon Elastic Block Store'
set_wipefs /dev/nvme1n1 ''
set_ebs /dev/nvme1n1 /dev/sdf
assert_fail blank_wrong_ebs_only 1 'no blank disk has the EBS name'
set_ebs /dev/nvme1n1 b
assert_fail bare_suffix_is_not_ebs 1 'no blank disk has the EBS name'
set_ebs /dev/nvme1n1 xvdb
assert_ok blank_xvdb_disk1 1 /dev/nvme1n1
assert_fail disk1_never_disk2 2 'no blank disk has the EBS name'
set_ebs /dev/nvme1n1 sdc
assert_ok blank_sdc_disk2 2 /dev/nvme1n1
assert_fail disk2_never_disk1 1 'no blank disk has the EBS name'
set_wipefs /dev/nvme1n1 gpt
assert_fail protect_partition_table 2 'no disk 2 to install on'
set_wipefs /dev/nvme1n1 'ext4 DISK2 EXTRA'
assert_fail exact_label_only 2 'no disk 2 to install on'

# Two blanks: pick by EBS name
reset_fixture
set_disks '/dev/nvme1n1 disk Amazon Elastic Block Store' \
  '/dev/nvme2n1 disk Amazon Elastic Block Store'
set_wipefs /dev/nvme1n1 ''
set_wipefs /dev/nvme2n1 ''
set_ebs /dev/nvme1n1 /dev/sdb
set_ebs /dev/nvme2n1 /dev/sdc
assert_ok two_blanks_ebs_disk1 1 /dev/nvme1n1
assert_ok two_blanks_ebs_disk2 2 /dev/nvme2n1
set_ebs /dev/nvme2n1 xvdb
assert_fail ambiguous_device_names 1 'more than one blank disk'
set_wipefs /dev/nvme2n1 'ext4 DISK1'
assert_ok label_over_blank_ebs 1 /dev/nvme2n1

# QEMU: sole blank without EBS name, disk 1 only
reset_fixture
set_disks '/dev/nvme1n1 disk Amazon Elastic Block Store'
set_wipefs /dev/nvme1n1 ''
set_ebs /dev/nvme1n1 ''
assert_ok qemu_sole_blank_disk1 1 /dev/nvme1n1

reset_fixture
set_disks '/dev/nvme1n1 disk Amazon Elastic Block Store'
set_wipefs /dev/nvme1n1 ''
set_ebs /dev/nvme1n1 ''
assert_fail qemu_sole_blank_not_disk2 2 'no EBS device name'

reset_fixture
set_disks '/dev/nvme1n1 disk Amazon Elastic Block Store' \
  '/dev/nvme2n1 disk Amazon Elastic Block Store'
set_wipefs /dev/nvme1n1 ''
set_wipefs /dev/nvme2n1 ''
assert_fail qemu_two_blanks_ambiguous 1 'cannot tell which disk is disk 1'

# BOOT_CTRL parent excluded from candidates
reset_fixture
echo /dev/nvme1n1 > "$fix_dir/boot_pkname"
set_disks '/dev/nvme1n1 disk Amazon Elastic Block Store'
set_wipefs /dev/nvme1n1 $'ext4  DISK1\n'
assert_fail boot_parent_not_candidate 1 'there is no disk 1'

# Instance store skipped
reset_fixture
set_disks '/dev/nvme2n1 disk NVMe Instance Storage'
assert_fail instance_store_skipped 1 'there is no disk 1'

# Device read errors (fail closed)
reset_fixture
set_disks '/dev/nvme1n1 disk Amazon Elastic Block Store'
set_wipefs_fail /dev/nvme1n1
assert_fail wipefs_read_error 1 'cannot read the signatures'

reset_fixture
set_disks '/dev/nvme1n1 disk Amazon Elastic Block Store'
touch "$fix_dir/short_id"
assert_fail short_identify 1 'cannot read the EBS name'

reset_fixture
set_disks '/dev/nvme1n1 disk Amazon Elastic Block Store'
set_wipefs /dev/nvme1n1 ''
set_nvme_fail /dev/nvme1n1
assert_fail nvme_read_error 1 'cannot read the EBS name'

reset_fixture
touch "$fix_dir/blkid_fail"
assert_fail missing_boot_ctrl 1 'cannot find the disk of the BOOT_CTRL partition'

echo "disks.sh: $pass passed, $failures failed"
[ "$failures" -eq 0 ]
