#!/bin/bash
# Unit tests for complete_install_request. Temp S3 markers only; no QEMU, no real AWS.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
install_disk_sh=$repo/stage0/rootfs/usr/local/lib/ec2-install-boot/install-disk.sh
bucket=$(mktemp -d)
pass=0
failures=0
trap 'rm -rf "$bucket"' EXIT
say() { :; }
die() { echo "die: $*" >&2; exit 1; }

value() { sed -n "s/^$1=//p" <<< "$state"; }

# shellcheck source=/dev/null
. "$install_disk_sh"

. "$repo/test/disk-assertions.sh"

touch_marker() {
  mkdir -p "$bucket/$(dirname "$1")"
  : > "$bucket/$1"
}

has_marker() { [ -e "$bucket/$1" ]; }

# Compare each request to the expected writes. The temporary directory is
# shared with the subshell so a failing command cannot hide later calls.
reset_bucket() {
  rm -rf "$bucket/instances"
  : > "$bucket/calls"
  fail_at=
  fail_code=1
  state=$'INSTANCE_ID=i-test\nHOLD=no\nBOOT=disk0\n'
  state+="NEXTBOOT=$1"$'\n'
  [ -z "$1" ] || touch_marker "instances/i-test/$1/nextboot"
  shift
  touch_marker instances/i-test/boot/disk0
  for disk in "$@"; do
    state+="${disk^^}_INSTALL=yes"$'\n'
    touch_marker "instances/i-test/$disk/install"
  done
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
  [ "$*" != "$fail_at" ] || return "$fail_code"
  case "$1 $2" in
    "self delete")
      has_marker "$3" || die "unexpected delete: $3"
      rm "$bucket/$3" ;;
    "self boot")
      [ "${EIB_SELF_BOOT_INSTALL_COMPLETE:-}" = 1 ] ||
        die "self boot without install-complete guard"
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
      complete_install_request disk1
      want+=("self delete instances/i-test/disk1/install")
      has_marker instances/i-test/disk2/install || die "cleared the second request early"
      [ -z "$next" ] || has_marker "instances/i-test/$next/nextboot" || die "cleared nextboot early"
    fi
    last=${targets##* }
    complete_install_request "$last"
    [ -z "$next" ] || want+=("self delete instances/i-test/$next/nextboot")
    want+=("self delete instances/i-test/$last/install")
    [ -z "$next" ] || want+=("self boot $next")
    expect_out "install $targets then ${next:-stay}" "$(printf '%s\n' "${want[@]}")" cat "$bucket/calls"
    has_marker "instances/i-test/boot/${next:-disk0}" || die "wrong boot target"
  done
done

first="self delete instances/i-test/disk1/install"
clear="self delete instances/i-test/disk1/nextboot"
last="self delete instances/i-test/disk2/install"
boot="self boot disk1"
for fail in "$first" "$clear" "$last" "$boot"; do
  reset_bucket disk1 disk1 disk2
  fail_at=$fail
  fail_code=75
  disk=disk2
  case $fail in
    "$first") disk=disk1; want=("$first") ;;
    "$clear") want=("$clear") ;;
    "$last") want=("$clear" "$last") ;;
    "$boot") want=("$clear" "$last" "$boot"); fail_code=1 ;;
  esac
  if [ "$disk" = disk2 ]; then
    complete_install_request disk1
    : > "$bucket/calls"
  fi
  expect_rc "failure at $fail" "$fail_code" complete_install_request "$disk"
  expect_out "stop at $fail" "$(printf '%s\n' "${want[@]}")" cat "$bucket/calls"
  valid_state || die "invalid request left after $fail"
done

expect_die bad_disk "unknown OS disk" complete_install_request disk0
echo "complete-request.sh: $pass passed, $failures failed"
[ "$failures" -eq 0 ]
