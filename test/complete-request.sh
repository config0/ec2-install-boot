#!/bin/bash
# Unit tests for complete_install_request. Temp S3 markers only; no QEMU, no real AWS.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
lib=$repo/stage0/rootfs/usr/local/lib/ec2-install-boot
install_disk_sh=$lib/install-disk.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
bucket=$tmp/bucket
mkdir -p "$bucket" "$tmp/work"
pass=0
failures=0
request_at=2026-12-26T12:00:00.123456789Z
s3_show=
fail_count=0
cancel_on_completion_retry=
partial_self_boot=
self_boot_calls=0
supersede_on_self_boot_retry=
say() { :; }
die() { echo "die: $*" >&2; exit 1; }
sleep() { :; }
begin_completion() {
  install_request_at=$request_at
  install_nextboot=$(value NEXTBOOT)
  install_completion_phase=yes
  original_state=$state
}

assert_state_unchanged() {
  [ "$state" = "$original_state" ] ||
    die "global state changed during install completion"
}

value() { sed -n "s/^$1=//p" <<< "$state"; }

# shellcheck source=/dev/null
. "$lib/stage0.sh"
work=$tmp/work
# shellcheck source=/dev/null
. "$repo/rootfs/usr/local/lib/ec2-install-boot/boot-disk.sh"
. "$install_disk_sh"

. "$repo/test/disk-assertions.sh"

touch_marker() {
  mkdir -p "$bucket/$(dirname "$1")"
  : > "$bucket/$1"
}

has_marker() { [ -e "$bucket/$1" ]; }

reset_bucket() {
  local next=$1
  shift
  rm -rf "$bucket/instances"
  : > "$bucket/calls"
  fail_at=
  fail_code=1
  fail_count=0
  cancel_on_completion_retry=
  partial_self_boot=
  self_boot_calls=0
  supersede_on_self_boot_retry=
  memory_reset_install_cancel_observed
  state=$'INSTANCE_ID=i-test\nROLE_ID=role-7b382c\nHOLD=no\nBOOT=disk0\nPROBLEM=\n'
  state+="REQUEST_AT=$request_at"$'\n'
  state+="NEXTBOOT=$next"$'\n'
  [ -z "$next" ] || touch_marker "instances/i-test/$next/nextboot"
  touch_marker instances/i-test/boot/disk0
  for disk in "$@"; do
    state+="${disk^^}_INSTALL=yes"$'\n'
    touch_marker "instances/i-test/$disk/install"
  done
  s3_show=$state
}

# Check the ordering rules after every successful mutation, including
# the interval with an empty boot folder between the two writes of self boot.
valid_state() {
  local dir=$bucket/instances/i-test
  if [ -e "$dir/disk1/install" ] || [ -e "$dir/disk2/install" ]; then
    [ ! -e "$dir/boot/disk1" ] && [ ! -e "$dir/boot/disk2" ]
  else
    [ ! -e "$dir/disk1/nextboot" ] && [ ! -e "$dir/disk2/nextboot" ]
  fi
}

ec2-install-boot() {
  echo "$*" >> "$bucket/calls"
  if [ "$*" = "$fail_at" ]; then
    fail_count=$((fail_count + 1))
    [ "$fail_code" = 75 ] && [ "$fail_count" = 1 ] && return 75
    [ "$fail_code" != 75 ] && return "$fail_code"
  fi
  case "$1 $2" in
    "self show")
      if [ -n "${cancel_on_completion_retry:-}" ] && [ "${fail_count:-0}" -ge 1 ]; then
        s3_show=$(sed "s/^REQUEST_AT=.*/REQUEST_AT=$request_at-new/" <<< "$s3_show")
      fi
      if [ -n "${supersede_on_self_boot_retry:-}" ] && [ "${self_boot_calls:-0}" -ge 1 ]; then
        case $supersede_on_self_boot_retry in
          new_disk0)
            s3_show=$(sed "s/^REQUEST_AT=.*/REQUEST_AT=$request_at-new/" <<< "$s3_show")
            touch_marker instances/i-test/boot/disk0
            ;;
          hold) s3_show=$(sed 's/^HOLD=no/HOLD=yes/' <<< "$s3_show") ;;
          role) s3_show=${s3_show/role-7b382c/role-8f291a} ;;
          other_os) s3_show=$(sed 's/^BOOT=disk0/BOOT=disk2/' <<< "$s3_show") ;;
        esac
      fi
      printf '%s' "$s3_show" ;;
    "self delete")
      case $3 in
        */disk1/install) s3_show=$(sed 's/^DISK1_INSTALL=yes/DISK1_INSTALL=no/' <<< "$s3_show") ;;
        */disk2/install) s3_show=$(sed 's/^DISK2_INSTALL=yes/DISK2_INSTALL=no/' <<< "$s3_show") ;;
        */nextboot) s3_show=$(sed 's/^NEXTBOOT=.*/NEXTBOOT=/' <<< "$s3_show") ;;
      esac
      rm -f "$bucket/$3" ;;
    "self boot")
      self_boot_calls=$((self_boot_calls + 1))
      [ "${EIB_HANDOVER_FAILED:-}" = yes ] || die "final self boot without handover marker env"
      case ${EIB_SELF_BOOT_INSTALL_COMPLETE:-} in
        "$request_at") ;;
        absent)
          [ -n "${partial_self_boot:-}" ] && [ "$self_boot_calls" -ge 2 ] ||
            die "self boot without install-complete guard"
          ;;
        *) die "self boot without install-complete guard" ;;
      esac
      if [ -n "${partial_self_boot:-}" ] && [ "$self_boot_calls" = 1 ]; then
        rm -f "$bucket/instances/i-test/boot/disk0"
        case $partial_self_boot in
          disk0_deleted)
            s3_show=$(sed 's/^REQUEST_AT=.*/REQUEST_AT=absent/' <<< "$s3_show")
            return 75
            ;;
          after_write)
            valid_state || die "invalid state while changing the boot target"
            touch_marker "instances/i-test/boot/$3"
            s3_show=$(sed -e 's/^REQUEST_AT=.*/REQUEST_AT=absent/' -e "s/^BOOT=.*/BOOT=$3/" <<< "$s3_show")
            return 75
            ;;
        esac
      fi
      rm -f "$bucket/instances/i-test/boot/disk0"
      valid_state || die "invalid state while changing the boot target"
      touch_marker "instances/i-test/boot/$3" ;;
    *) die "unexpected command: $*" ;;
  esac
  valid_state || die "invalid state after $*"
}

# All nine install states from section 2, including booting the other OS.
for next in '' disk1 disk2; do
  for targets in disk1 disk2 'disk1 disk2'; do
    reset_bucket "$next" $targets
    want=()
    if [ "$targets" = 'disk1 disk2' ]; then
      begin_completion
      complete_install_request disk1
      assert_state_unchanged
      want+=("self show" "self show" "self delete instances/i-test/disk1/install")
      has_marker instances/i-test/disk2/install || die "cleared the second request early"
      [ -z "$next" ] || has_marker "instances/i-test/$next/nextboot" || die "cleared nextboot early"
    fi
    last=${targets##* }
    begin_completion
    complete_install_request "$last"
    assert_state_unchanged
    want+=("self show")
    if [ -n "$next" ]; then
      want+=("self show" "self delete instances/i-test/$next/nextboot")
    fi
    want+=("self show" "self delete instances/i-test/$last/install")
    [ -z "$next" ] || want+=("self show" "self boot $next")
    expect_out "install $targets then ${next:-stay}" "$(printf '%s\n' "${want[@]}")" cat "$bucket/calls"
    has_marker "instances/i-test/boot/${next:-disk0}" || die "wrong boot target"
  done
done

first="self delete instances/i-test/disk1/install"
clear="self delete instances/i-test/disk1/nextboot"
last="self delete instances/i-test/disk2/install"
boot="self boot disk1"
# One-shot 75 at each S3 step: completion retries locally and finishes.
for fail in "$first" "$clear" "$last" "$boot"; do
  reset_bucket disk1 disk1 disk2
  fail_at=$fail
  fail_code=75
  disk=disk2
  case $fail in
    "$first")
      disk=disk1
      want=("self show" "self show" "$first" "self show" "$first")
      ;;
    "$clear")
      want=("self show" "self show" "$clear" "self show" "$clear" "self show" "$last" "self show" "self boot disk1")
      ;;
    "$last")
      want=("self show" "self show" "$clear" "self show" "$last" "self show" "$last" "self show" "self boot disk1")
      ;;
    "$boot")
      fail_code=1
      want=("self show" "self show" "$clear" "self show" "$last" "self show" "$boot")
      ;;
  esac
  if [ "$disk" = disk2 ]; then
    begin_completion
    complete_install_request disk1
    : > "$bucket/calls"
    fail_count=0
  fi
  begin_completion
  if [ "$fail_code" = 75 ]; then
    expect_rc "retry after $fail" 0 complete_install_request "$disk"
  else
    expect_rc "failure at $fail" 1 complete_install_request disk2
  fi
  expect_out "calls after $fail" "$(printf '%s\n' "${want[@]}")" cat "$bucket/calls"
  valid_state || die "invalid request left after $fail"
done

# Cancellation during completion retry: superseded REQUEST_AT stops without boot.
reset_bucket '' disk1
cancel_on_completion_retry=yes
fail_at="$first"
fail_code=75
fail_count=0
begin_completion
expect_rc cancel_during_completion_retry 0 complete_install_request disk1
cancel_on_completion_retry=
if grep -Fq 'self boot' "$bucket/calls"; then die "boot ran after cancellation"; fi
[ -f "$work/install-cancel-observed" ] || die "cancel marker missing after completion retry cancellation"
echo "PASS: cancel during completion retry"
pass=$((pass + 1))

# Partial guarded self boot: exit 75 after clearing boot/disk0, then retry with absent.
completion_boot_want() {
  printf '%s\n' \
    "self show" \
    "self show" \
    "self delete instances/i-test/disk1/nextboot" \
    "self show" \
    "self delete instances/i-test/disk1/install" \
    "self show" \
    "self boot disk1" \
    "self show" \
    "self boot disk1"
}
for partial in disk0_deleted after_write; do
  reset_bucket disk1 disk1
  partial_self_boot=$partial
  begin_completion
  complete_install_request disk1
  assert_state_unchanged
  [ -z "${EIB_HANDOVER_FAILED:-}" ] || die "EIB_HANDOVER_FAILED still set after partial $partial retry"
  partial_self_boot=
  expect_out "partial $partial" "$(completion_boot_want)" cat "$bucket/calls"
  has_marker instances/i-test/boot/disk1 || die "partial $partial missed boot target"
  echo "PASS: partial self boot $partial under errexit"
  pass=$((pass + 1))
done

for case_name in new_disk0 hold other_os role; do
  reset_bucket disk1 disk1
  partial_self_boot=disk0_deleted
  supersede_on_self_boot_retry=$case_name
  begin_completion
  expect_rc "supersede on self boot retry $case_name" 0 complete_install_request disk1
  supersede_on_self_boot_retry=
  partial_self_boot=
  boot_count=$(grep -c '^self boot' "$bucket/calls" || true)
  [ "$boot_count" = 1 ] || die "expected one self boot after $case_name supersede, got $boot_count"
  [ -f "$work/install-cancel-observed" ] || die "cancel marker missing after $case_name supersede"
  echo "PASS: self boot retry superseded on $case_name"
  pass=$((pass + 1))
done

# Install markers are gone but guarded self boot fails for good: handover env was set on the boot call.
reset_bucket disk1 disk1
fail_at="self boot disk1"
fail_code=1
begin_completion
expect_rc handover_self_boot_failed 1 complete_install_request disk1
boot_count=$(grep -c '^self boot' "$bucket/calls" || true)
[ "$boot_count" = 1 ] || die "expected one failed final self boot, got $boot_count"
has_marker instances/i-test/boot/disk0 || die "boot/disk0 should remain when final self boot fails early"
echo "PASS: permanent final self boot failure after install cleanup"
pass=$((pass + 1))

# delete on an absent marker succeeds like S3.
reset_bucket '' disk1
rm -f "$bucket/instances/i-test/disk1/install"
state=$(sed 's/^DISK1_INSTALL=yes/DISK1_INSTALL=no/' <<< "$state")
s3_show=$state
ec2-install-boot self delete instances/i-test/disk1/install
echo "PASS: self delete on absent install marker"
pass=$((pass + 1))

expect_die bad_disk "unknown OS disk" complete_install_request disk0
echo "complete-request.sh: $pass passed, $failures failed"
[ "$failures" -eq 0 ]