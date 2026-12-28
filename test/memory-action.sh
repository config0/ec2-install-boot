#!/bin/bash
# Unit tests for memory_action and memory_status. Temp fixtures only; no devices or reboots.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
lib=$repo/stage0/rootfs/usr/local/lib/ec2-install-boot
boot_disk_sh=$repo/rootfs/usr/local/lib/ec2-install-boot/boot-disk.sh
install_disk_sh=$lib/install-disk.sh
. "$lib/stage0.sh"
. "$boot_disk_sh"
. "$install_disk_sh"
. "$repo/test/disk-assertions.sh"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
disk0=$tmp/disk0
work=$tmp/work
root=$tmp/target
mkdir "$work" "$root"
pass=0
failures=0
say() { echo "say: $*" >> "$work/log"; }
die() { say "$*"; exit 1; }
value() { sed -n "s/^$1=//p" <<< "$state"; }

mount() {
  [ "$*" = "LABEL=BOOT_CTRL $disk0" ] || die "unexpected mount $*"
  mount_calls=$((mount_calls + 1))
}

runs_since_calls=()
fresh_show=
fresh_show_fail_after_first=
self_show_calls=0
self_boot_rc=1
ec2-install-boot() {
  if [[ $1 = self && $2 = boot ]]; then
    [ "${EIB_HANDOVER_FAILED:-}" = yes ] || die "unexpected self boot without handover marker"
    fresh_show=$(sed 's/^REQUEST_AT=.*/REQUEST_AT=absent/' <<< "$fresh_show")
    return "$self_boot_rc"
  fi
  if [[ $1 = self && $2 = show ]]; then
    [ -n "$fresh_show" ] || die "unexpected self show without fresh_show stub"
    if [ -n "$fresh_show_fail_after_first" ]; then
      self_show_calls=$(($(cat "$work/self-show-calls" 2>/dev/null || echo 0) + 1))
      printf '%s\n' "$self_show_calls" >"$work/self-show-calls"
      if [ "$self_show_calls" -gt 1 ]; then
        return 75
      fi
    fi
    printf '%s\n' "$fresh_show"
    return 0
  fi
  [[ $1 = self && $2 = status ]] || die "unexpected command $*"
  shift 2
  status_calls+=("$*")
  runs_since_calls+=("${EIB_RUNS_SINCE:-}")
  [ "$1" = runs ] && printf '%s\n' "${EIB_RUNS_SINCE:-}" >>"$work/runs-since-log"
  printf '%s\n' "$*" >> "$work/status-calls"
  if [ "$1" = stays ]; then
    tail -n 1 "$work/log" > "$work/reason"
    printf '%s\n' "${EIB_HANDOVER_FAILED:-}" >>"$work/handover-at-stays"
  fi
  return "$status_rc"
}

fill_complete() {
  local diskN=$1 image=$2
  mkdir -p "$disk0/$diskN"
  printf '%s\n' $'INSTANCE_ID=i-test\nROLE_ID=role-7b382c' > "$disk0/$diskN/owner"
  printf '%s\n' "$image" > "$disk0/$diskN/image"
  printf v > "$disk0/$diskN/stage1-vmlinuz"
  printf i > "$disk0/$diskN/stage1-initrd.img"
}

base_state() {
  state=$'INSTANCE_ID=i-test\nROLE_ID=role-7b382c\nHOLD=no\nBOOT=disk0\nPROBLEM=\nNEXTBOOT=\n'
  state+=$'DISK1_INSTALL=no\nDISK1_BROKEN=\nDISK1_STAGE0_SCRIPTS=\nDISK1_STAGE2_SCRIPTS=\n'
  state+=$'DISK1_STAGE1_IMAGE=s1-disk1\nDISK1_STAGE2_IMAGE=s2-disk1\nDISK1_TRANSITION=switchroot\nDISK1_KERNEL_OPTIONS=\n'
  state+=$'DISK2_INSTALL=no\nDISK2_BROKEN=\nDISK2_STAGE0_SCRIPTS=\nDISK2_STAGE2_SCRIPTS=\n'
  state+=$'DISK2_STAGE1_IMAGE=s1-disk2\nDISK2_STAGE2_IMAGE=s2-disk2\nDISK2_TRANSITION=switchroot\nDISK2_KERNEL_OPTIONS=\n'
  state+=$'REQUEST_AT=test-at-default\n'
}

patch_state() {
  local key=$1 val=$2 line out=
  while IFS= read -r line || [ -n "$line" ]; do
    if [[ $line == "${key}="* ]]; then line="${key}=${val}"; fi
    out+="$line"$'\n'
  done <<< "$state"
  state=${out%$'\n'}
}

reset_run() {
  memory_reboot_target=
  memory_disk0_mounted=no
  memory_install_request_state=
  status_calls=()
  runs_since_calls=()
  status_rc=0
  mount_calls=0
  steps=
  rm -rf "${disk0:?}"/*
  mkdir -p "$disk0"
  : > "$work/log"
  rm -f "$work/runs-published" "$work/runs-retry-published" "$work/runs-since" "$work/disk2-since" "$work/runs-since-log" "$work/status-calls"
  fresh_show=
  fresh_show_fail_after_first=
  self_show_calls=0
  self_boot_rc=1
  rm -f "$work/install-cancel-observed" "$work/handover-at-stays"
  : >"$work/self-show-calls"
  base_state
}

preflight_installs() { steps+=check; }
run_installs() { steps+=install; }

# exit75: leave through on_exit as boot.sh does after a registry or S3 retry.
exit75() {
  (
    trap 'on_exit' EXIT
    exit 75
  ) || [ $? = 75 ]
}

# exit_trap: real on_exit with the original self show left in $state.
exit_trap() {
  local rc=$1
  (
    trap 'on_exit' EXIT
    exit "$rc"
  ) || [ $? = "$rc" ]
}

superseded_fresh_show() {
  fresh_show=$'INSTANCE_ID=i-test\nROLE_ID=role-7b382c\nHOLD=no\nBOOT=disk1\nPROBLEM=\nNEXTBOOT=\n'
  fresh_show+=$'DISK1_INSTALL=no\nDISK1_BROKEN=\nDISK1_STAGE0_SCRIPTS=\nDISK1_STAGE2_SCRIPTS=\n'
  fresh_show+=$'DISK1_STAGE1_IMAGE=s1-disk1\nDISK1_STAGE2_IMAGE=s2-disk1\nDISK1_TRANSITION=switchroot\nDISK1_KERNEL_OPTIONS=\n'
  fresh_show+=$'DISK2_INSTALL=no\nDISK2_BROKEN=\nDISK2_STAGE0_SCRIPTS=\nDISK2_STAGE2_SCRIPTS=\n'
  fresh_show+=$'DISK2_STAGE1_IMAGE=s1-disk2\nDISK2_STAGE2_IMAGE=s2-disk2\nDISK2_TRANSITION=switchroot\nDISK2_KERNEL_OPTIONS=\n'
  fresh_show+=$'REQUEST_AT=2026-01-01T00:00:00Z "superseded-etag"\n'
}

retry_status_calls() { wc -l < "$work/status-calls"; }
retry_last_status() { tail -n 1 "$work/status-calls"; }

# Include the caller's final status write for successful stays.
act() {
  memory_action
  if [ -z "$memory_reboot_target" ]; then memory_status stays; fi
}

reset_run
patch_state PROBLEM 'the install request changed while settings were read'
memory_action
expect_rc failclosed_no_mount 0 test "$mount_calls" = 0
expect_rc failclosed_no_install 0 test -z "$steps"
: >"$work/status-calls"
exit_trap 0
expect_rc failclosed_skips_stays 1 grep -q '^stays\b' "$work/status-calls"
expect_rc failclosed_logged 0 grep -Fq 'the install request changed while settings were read' "$work/log"

reset_run
patch_state PROBLEM boot/disk9
expect_rc failclosed_invalid 1 memory_action
memory_mount_disk0
: >"$work/status-calls"
exit_trap 1
expect_rc failclosed_invalid_stays 0 grep -q '^stays\b' "$work/status-calls"

reset_run
patch_state HOLD yes
patch_state DISK1_INSTALL yes
printf pending > "$disk0/note"
act
expect_rc hold_no_mount 0 test "$mount_calls" = 0
expect_rc hold_no_install 0 test -z "$steps"
expect_rc hold_inherits_images 0 test "${status_calls[*]}" = stays
expect_out hold_preserves_note pending cat "$disk0/note"

reset_run
patch_state HOLD yes
patch_state ROLE_ID ''
act
expect_rc standby_preserves_prior_images 0 test "${status_calls[*]}" = stays
expect_rc standby_no_mount 0 test "$mount_calls" = 0

reset_run
patch_state HOLD yes
patch_state ROLE_ID ''
patch_state PROBLEM 'AccessDenied reading used/i-test'
act
expect_rc denied_hold_inherits_images 0 test "${status_calls[*]}" = stays
expect_rc denied_hold_reports_reason 0 grep -Fq 'AccessDenied reading used/i-test' "$work/log"
expect_rc denied_hold_no_mount 0 test "$mount_calls" = 0
expect_rc denied_hold_no_boot 0 test -z "$memory_reboot_target"

# The operator can enroll between status writes. A launch without membership
# must never publish runs, even briefly.
reset_run
patch_state ROLE_ID ''
patch_state PROBLEM 'missing membership'
printf pending > "$disk0/note"
unregistered_launch() {
  mount() { touch "$work/mounted"; }
  trap on_exit EXIT
  memory_action
}
expect_rc unregistered_stays 1 unregistered_launch
expect_rc unregistered_no_mount 1 test -e "$work/mounted"
expect_out unregistered_preserves_note pending cat "$disk0/note"
expect_out unregistered_only_stays stays cat "$work/status-calls"
expect_rc unregistered_reason 0 grep -Fq 'missing membership' "$work/log"
expect_rc unregistered_failure 0 grep -Fq 'FAILED, staying in the memory OS' "$work/log"

reset_run
state=
exit_trap 1
expect_rc unverified_launch_inherits_images 0 test "$(retry_last_status)" = stays

reset_run
patch_state BOOT disk1
patch_state PROBLEM boot/disk9
printf 'bad switch' > "$disk0/note"
act
expect_rc note_before_problem 0 grep -q 'bad switch' "$work/reason"
expect_rc consumed_note 1 test -e "$disk0/note"
expect_rc note_prevents_reboot 0 test -z "$memory_reboot_target"
expect_rc invalid_request 1 memory_action
expect_rc problem_logged 0 grep -q 'boot/disk9' "$work/log"

reset_run
patch_state BOOT disk9
expect_rc invalid_boot 1 memory_action

reset_run
patch_state BOOT disk1
expect_rc incomplete_boot 1 memory_action
expect_rc no_grub_marker 1 test -e "$disk0/grub-disk1"

reset_run
patch_state BOOT disk1
fill_complete disk1 web-v1
patch_state DISK1_KERNEL_OPTIONS 'isolcpus=1'
act
expect_rc boot_disk1 0 test "$memory_reboot_target" = disk1
expect_rc disk1_marker 0 test -f "$disk0/grub-disk1"
expect_out disk1_options isolcpus=1 read_kernel_options disk1

reset_run
patch_state BOOT disk2
fill_complete disk2 web-v2
write_kernel_options disk2 keep-me
patch_state DISK2_BROKEN 'lookup failed'
act
expect_rc boot_disk2 0 test "$memory_reboot_target" = disk2
expect_out boot_keep_options keep-me read_kernel_options disk2

reset_run
patch_state DISK1_INSTALL yes
act
expect_rc install_order 0 test "$steps" = checkinstall
expect_out assigned_status_order $'runs disk0  \nstays disk0  ' cat "$work/status-calls"
expect_rc install_stay 0 test -z "$memory_reboot_target"
expect_rc install_reason 0 grep -q 'install is done' "$work/reason"

reset_run
patch_state DISK1_INSTALL yes
patch_state NEXTBOOT disk2
fill_complete disk2 img-two
act
expect_rc install_nextboot 0 test "$memory_reboot_target" = disk2
expect_rc disk2_marker 0 test -f "$disk0/grub-disk2"

reset_run
fill_complete disk1 one
fill_complete disk2 two
memory_mount_disk0
memory_status runs
boot_status starts disk2
expect_rc boot_status_triple 0 test "${status_calls[0]}" = 'runs disk0 one two'
expect_rc stage1_status_triple 0 test "${status_calls[1]}" = 'starts disk2 one two'

reset_run
status_rc=75
patch_state BOOT disk1
fill_complete disk1 web-v1
act
expect_rc status_failure_does_not_block_boot 0 test "$memory_reboot_target" = disk1

reset_run
fill_complete disk1 one
memory_mount_disk0
memory_status runs
memory_status runs
expect_rc initial_runs_once 0 test "${#status_calls[@]}" = 1
expect_rc initial_runs_flag 0 test -f "$work/runs-published"
expect_rc initial_runs_since_file 0 test -f "$work/runs-since"
expect_rc initial_runs_since_env 0 test -n "${runs_since_calls[0]}"
expect_rc initial_runs_since_matches 0 test "${runs_since_calls[0]}" = "$(<"$work/runs-since")"

reset_run
fill_complete disk1 one
memory_mount_disk0
status_rc=1
memory_status runs
status_rc=0
memory_status runs
expect_rc initial_runs_retries_after_fail 0 test "${#status_calls[@]}" = 2
expect_rc initial_runs_flag_after_success 0 test -f "$work/runs-published"
expect_rc initial_runs_stable_since 0 test "${runs_since_calls[0]}" = "${runs_since_calls[1]}"

reset_run
patch_state DISK1_INSTALL yes
act
expect_rc install_publishes_initial_runs 0 test "${status_calls[0]#runs disk0}" '!=' "${status_calls[0]}"

reset_run
fill_complete disk2 img-two
memory_mount_disk0
memory_status runs yes
expect_rc disk2_only_status 0 test "${status_calls[0]}" = 'runs disk0  img-two'

reset_run
fill_complete disk1 same-img
memory_mount_disk0
: >"$work/runs-published"
printf '2026-06-01T12:00:00Z\n' >"$work/runs-since"
memory_status runs yes
expect_rc completion_runs_forced 0 test "${status_calls[0]}" = 'runs disk0 same-img '
expect_rc completion_runs_forced_since 0 test "${runs_since_calls[0]}" = '2026-06-01T12:00:00Z'

reset_run
patch_state DISK1_INSTALL yes
: >"$work/runs-published"
act
expect_rc retry_still_preflights 0 test "$steps" = checkinstall

reset_run
fill_complete disk1 one
memory_mount_disk0
memory_status runs
since_at_first="${runs_since_calls[0]}"
: >"$work/status-calls"
: >"$work/runs-since-log"
exit75
expect_rc retry_publishes_runs_once 0 test "$(retry_status_calls)" = 1
expect_rc retry_publishes_runs_word 0 test "$(retry_last_status)" = 'runs disk0 one '
expect_rc retry_flag 0 test -f "$work/runs-published"
expect_rc retry_retry_flag 0 test -f "$work/runs-retry-published"
expect_rc retry_skips_stays 1 grep -qx 'stays disk0' "$work/status-calls"
expect_rc retry_same_runs_since 0 test "$(<"$work/runs-since")" = "$since_at_first"
expect_rc retry_on_exit_exports_since 0 test "$(tail -n 1 "$work/runs-since-log")" = "$since_at_first"

reset_run
fill_complete disk1 one
memory_mount_disk0
memory_status runs
: >"$work/runs-retry-published"
: >"$work/status-calls"
exit75
expect_rc retry_skips_second_publish 0 test "$(retry_status_calls)" = 0

reset_run
fill_complete disk1 one
memory_mount_disk0
memory_status runs
: >"$work/status-calls"
status_rc=1
exit75
expect_rc retry_retries_after_fail 0 test "$(retry_status_calls)" = 1
expect_rc retry_no_flag_after_fail 1 test -f "$work/runs-retry-published"
status_rc=0
: >"$work/status-calls"
exit75
expect_rc retry_flag_after_success 0 test "$(retry_status_calls)" = 1
expect_rc retry_retry_flag_after_success 0 test -f "$work/runs-retry-published"

reset_run
printf '2026-01-01T00:00:00Z\n' >"$work/runs-since"
patch_state DISK2_INSTALL yes
memory_begin_disk2_phase
expect_rc disk2_phase_created 0 test -f "$work/disk2-since"
expect_rc disk2_phase_once 0 test "$(<"$work/disk2-since")" '!=' '2026-01-01T00:00:00Z'
disk2_ts=$(<"$work/disk2-since")
memory_begin_disk2_phase
expect_rc disk2_phase_not_reset 0 test "$(<"$work/disk2-since")" = "$disk2_ts"

reset_run
printf '2026-06-15T08:00:00Z\n' >"$work/runs-since"
patch_state DISK2_INSTALL yes
memory_mount_disk0
memory_export_runs_since
expect_rc disk2_only_uses_initial_since 0 test "$EIB_RUNS_SINCE" = '2026-06-15T08:00:00Z'
unset EIB_RUNS_SINCE
printf '2026-06-15T09:00:00Z\n' >"$work/disk2-since"
memory_export_runs_since
expect_rc dual_uses_disk2_since 0 test "$EIB_RUNS_SINCE" = '2026-06-15T09:00:00Z'

reset_run
printf '2026-01-01T00:00:00Z\n' >"$work/runs-since"
patch_state DISK2_INSTALL yes
fill_complete disk1 img-one
memory_mount_disk0
memory_begin_disk2_phase
disk2_since=$(<"$work/disk2-since")
expect_rc dual_disk2_since_before_completion 0 test -n "$disk2_since"
: >"$work/runs-published"
runs_since_calls=()
memory_status runs yes
expect_rc dual_completion_uses_disk2_since 0 test "${runs_since_calls[0]}" = "$disk2_since"

reset_run
fill_complete disk1 img-boundary
memory_mount_disk0
printf '2026-06-01T12:00:00Z\n' >"$work/runs-since"
patch_state DISK2_INSTALL yes
memory_begin_disk2_phase
status_rc=1
expect_rc publish_flag_fails_once 1 memory_publish_runs_flag "$work/runs-published"
expect_rc publish_flag_no_touch 1 test -f "$work/runs-published"
status_rc=0
expect_rc publish_flag_succeeds 0 memory_publish_runs_flag "$work/runs-published"
expect_rc publish_flag_touched 0 test -f "$work/runs-published"
expect_rc publish_flag_disk2_since 0 test "$(tail -n 1 "$work/runs-since-log")" = "$(<"$work/disk2-since")"

# Regression: assert_install_request_unchanged overwrites $state before exit 0; on_exit must use the boot snapshot.
guard_supersede_exit_trap() {
  (
    trap 'on_exit' EXIT
    memory_bind_install_request_state
    memory_mount_disk0
    install_request_at=$(value REQUEST_AT)
    superseded_fresh_show
    assert_install_request_unchanged disk2
  )
}

completion_supersede_exit_trap() {
  (
    trap 'on_exit' EXIT
    memory_bind_install_request_state
    memory_mount_disk0
    install_request_at=$(value REQUEST_AT)
    install_completion_phase=yes
    superseded_fresh_show
    completion_s3 :
  )
}

reset_run
patch_state DISK1_INSTALL yes
patch_state DISK2_INSTALL yes
patch_state REQUEST_AT 'orig-at-guard'
memory_bind_install_request_state
memory_mount_disk0
: >"$work/status-calls"
expect_rc guard_supersede_exits_clean 0 guard_supersede_exit_trap
expect_rc guard_disk2_supersede_skips_stays 1 grep -q '^stays\b' "$work/status-calls"

reset_run
patch_state DISK1_INSTALL yes
patch_state REQUEST_AT 'orig-at-completion'
memory_bind_install_request_state
memory_mount_disk0
: >"$work/status-calls"
expect_rc completion_supersede_exits_clean 0 completion_supersede_exit_trap
expect_rc completion_supersede_skips_stays 1 grep -q '^stays\b' "$work/status-calls"

reset_run
patch_state DISK1_INSTALL yes
patch_state REQUEST_AT 'orig-at-1'
memory_bind_install_request_state
superseded_fresh_show
memory_mount_disk0
: >"$work/status-calls"
exit_trap 0
expect_rc supersede_exit0_skips_stays 1 grep -q '^stays\b' "$work/status-calls"

reset_run
patch_state DISK1_INSTALL yes
patch_state REQUEST_AT 'orig-at-2'
memory_bind_install_request_state
superseded_fresh_show
memory_mount_disk0
: >"$work/status-calls"
exit_trap 1
expect_rc supersede_exit1_skips_stays 1 grep -q '^stays\b' "$work/status-calls"

reset_run
patch_state DISK1_INSTALL yes
patch_state REQUEST_AT 'finished-at'
fresh_show=${state//DISK1_INSTALL=yes/DISK1_INSTALL=no}
memory_mount_disk0
: >"$work/status-calls"
exit_trap 0
expect_rc completed_install_still_stays 0 grep -q '^stays\b' "$work/status-calls"

reset_run
patch_state DISK1_INSTALL yes
patch_state BOOT disk0
patch_state REQUEST_AT 'snapshot-at-unchanged'
snapshot_at_bind=$state
memory_bind_install_request_state
fresh_show=${snapshot_at_bind//REQUEST_AT=snapshot-at-unchanged/REQUEST_AT=2026-12-27T12:00:00Z "newer-etag"}
memory_mount_disk0
: >"$work/status-calls"
exit_trap 0
expect_rc request_at_only_supersede_skips_stays 1 grep -q '^stays\b' "$work/status-calls"
expect_rc request_at_only_supersede_keeps_snapshot 0 test "$memory_install_request_state" = "$snapshot_at_bind"

# Regression: first fresh read sees supersession; on_exit must not read again (exit 75 would wrongly publish stays).
supersede_exit_read75_trap() {
  (
    trap 'on_exit' EXIT
    memory_bind_install_request_state
    memory_mount_disk0
    install_request_at=$(value REQUEST_AT)
    superseded_fresh_show
    fresh_show_fail_after_first=yes
    assert_install_request_unchanged disk2
  )
}

reset_run
patch_state DISK1_INSTALL yes
patch_state DISK2_INSTALL yes
patch_state REQUEST_AT 'orig-at-exit-read75'
memory_bind_install_request_state
memory_mount_disk0
: >"$work/status-calls"
expect_rc supersede_exit_read75_clean 0 supersede_exit_read75_trap
expect_rc supersede_exit_read75_skips_stays 1 grep -q '^stays\b' "$work/status-calls"
expect_rc supersede_exit_read75_marker 0 test -f "$work/install-cancel-observed"
expect_rc supersede_exit_read75_one_show 0 test "$(<"$work/self-show-calls")" = 1

# Without the marker, exit re-read failing with 75 wrongly publishes stays.
reset_run
patch_state DISK1_INSTALL yes
patch_state REQUEST_AT 'orig-at-wrong-stays'
fill_complete disk1 old-image
memory_bind_install_request_state
memory_mount_disk0
superseded_fresh_show
fresh_show_fail_after_first=yes
self_show_calls=0
state=$(ec2-install-boot self show)
: >"$work/status-calls"
(
  trap 'on_exit' EXIT
  exit 0
) || true
expect_rc unmarked_exit_read75_inherits_images 0 test "$(retry_last_status)" = stays
expect_rc unmarked_exit_read75_two_shows 0 test "$(<"$work/self-show-calls")" = 2

reset_run
patch_state DISK1_INSTALL yes
patch_state REQUEST_AT 'orig-at-marker-stays'
memory_bind_install_request_state
memory_mount_disk0
superseded_fresh_show
fresh_show_fail_after_first=yes
self_show_calls=0
state=$(ec2-install-boot self show)
memory_mark_install_cancel_observed
: >"$work/status-calls"
(
  trap 'on_exit' EXIT
  exit 0
) || true
expect_rc marked_exit_read75_skips_stays 1 grep -q '^stays\b' "$work/status-calls"
expect_rc marked_exit_read75_one_show 0 test "$(<"$work/self-show-calls")" = 1

# Regression: completion_self_boot clears boot/disk0 then fails; absent REQUEST_AT is not supersession.
handover_post_install_show() {
  local out=$state
  out=${out//DISK1_INSTALL=yes/DISK1_INSTALL=no}
  out=${out//DISK2_INSTALL=yes/DISK2_INSTALL=no}
  out=${out//NEXTBOOT=disk2/NEXTBOOT=}
  out=${out//NEXTBOOT=disk1/NEXTBOOT=}
  printf '%s' "${out%$'\n'}"
}

handover_fail_exit_trap() {
  (
    trap 'on_exit' EXIT
    memory_bind_install_request_state
    memory_mount_disk0
    install_request_at=$(value REQUEST_AT)
    install_completion_phase=yes
    fresh_show=$(handover_post_install_show)
    completion_self_boot disk2
  )
}

reset_run
patch_state DISK2_INSTALL yes
patch_state REQUEST_AT 'orig-at-handover-fail'
memory_bind_install_request_state
memory_mount_disk0
: >"$work/status-calls"
expect_rc handover_fail_exits_one 1 handover_fail_exit_trap
expect_rc handover_fail_publishes_stays 0 grep -q '^stays\b' "$work/status-calls"
expect_rc handover_fail_stays_once 0 test "$(wc -l <"$work/status-calls")" = 1
expect_rc handover_fail_marker_at_stays 0 test "$(<"$work/handover-at-stays")" = yes

handover_exit_read_absent_trap() {
  local rc=$1
  export EIB_HANDOVER_FAILED=yes
  if [ -z "$fresh_show" ]; then
    fresh_show=$'INSTANCE_ID=i-test\nROLE_ID=role-7b382c\nHOLD=no\nBOOT=disk0\nPROBLEM=\nNEXTBOOT=\n'
    fresh_show+=$'DISK1_INSTALL=no\nDISK1_BROKEN=\nDISK1_STAGE0_SCRIPTS=\nDISK1_STAGE2_SCRIPTS=\n'
    fresh_show+=$'DISK1_STAGE1_IMAGE=s1-disk1\nDISK1_STAGE2_IMAGE=s2-disk1\nDISK1_TRANSITION=switchroot\nDISK1_KERNEL_OPTIONS=\n'
    fresh_show+=$'DISK2_INSTALL=no\nDISK2_BROKEN=\nDISK2_STAGE0_SCRIPTS=\nDISK2_STAGE2_SCRIPTS=\n'
    fresh_show+=$'DISK2_STAGE1_IMAGE=s1-disk2\nDISK2_STAGE2_IMAGE=s2-disk2\nDISK2_TRANSITION=switchroot\nDISK2_KERNEL_OPTIONS=\n'
    fresh_show+=$'REQUEST_AT=absent\n'
  fi
  (
    trap 'on_exit' EXIT
    memory_bind_install_request_state
    memory_mount_disk0
    exit "$rc"
  ) || [ $? = "$rc" ]
}

reset_run
patch_state DISK1_INSTALL yes
patch_state REQUEST_AT 'orig-at-handover-exit'
memory_bind_install_request_state
memory_mount_disk0
: >"$work/status-calls"
handover_exit_read_absent_trap 1
expect_rc handover_absent_exit_stays 0 grep -q '^stays\b' "$work/status-calls"

reset_run
patch_state DISK1_INSTALL yes
patch_state REQUEST_AT 'orig-at-handover-cancel'
memory_bind_install_request_state
memory_mount_disk0
memory_mark_install_cancel_observed
export EIB_HANDOVER_FAILED=yes
fresh_show=$'INSTANCE_ID=i-test\nROLE_ID=role-7b382c\nHOLD=no\nBOOT=disk0\nPROBLEM=\nNEXTBOOT=\n'
fresh_show+=$'DISK1_INSTALL=no\nDISK2_INSTALL=no\nREQUEST_AT=absent\n'
: >"$work/status-calls"
handover_exit_read_absent_trap 0
expect_rc handover_cancel_skips_stays 1 grep -q '^stays\b' "$work/status-calls"

reset_run
patch_state DISK1_INSTALL yes
patch_state REQUEST_AT 'orig-at-handover-hold'
memory_bind_install_request_state
memory_mount_disk0
export EIB_HANDOVER_FAILED=yes
fresh_show=$'INSTANCE_ID=i-test\nROLE_ID=role-7b382c\nHOLD=yes\nBOOT=disk0\nPROBLEM=\nNEXTBOOT=\n'
fresh_show+=$'DISK1_INSTALL=no\nDISK2_INSTALL=no\nREQUEST_AT=absent\n'
: >"$work/status-calls"
handover_exit_read_absent_trap 0
expect_rc handover_hold_skips_stays 1 grep -q '^stays\b' "$work/status-calls"

reset_run
patch_state DISK1_INSTALL yes
patch_state REQUEST_AT 'orig-at-handover-boot'
memory_bind_install_request_state
memory_mount_disk0
export EIB_HANDOVER_FAILED=yes
fresh_show=$'INSTANCE_ID=i-test\nROLE_ID=role-7b382c\nHOLD=no\nBOOT=disk2\nPROBLEM=\nNEXTBOOT=\n'
fresh_show+=$'DISK1_INSTALL=no\nDISK2_INSTALL=no\nREQUEST_AT=absent\n'
: >"$work/status-calls"
handover_exit_read_absent_trap 0
expect_rc handover_other_boot_skips_stays 1 grep -q '^stays\b' "$work/status-calls"

reset_run
patch_state DISK1_INSTALL yes
patch_state REQUEST_AT 'orig-at-handover-newer'
memory_bind_install_request_state
memory_mount_disk0
export EIB_HANDOVER_FAILED=yes
fresh_show=$'INSTANCE_ID=i-test\nROLE_ID=role-7b382c\nHOLD=no\nBOOT=disk0\nPROBLEM=\nNEXTBOOT=\n'
fresh_show+=$'DISK1_INSTALL=no\nDISK2_INSTALL=no\nREQUEST_AT=2026-12-27T12:00:00Z "newer-etag"\n'
: >"$work/status-calls"
handover_exit_read_absent_trap 0
expect_rc handover_newer_request_skips_stays 1 grep -q '^stays\b' "$work/status-calls"

echo "memory-action.sh: $pass passed, $failures failed"
[ "$failures" = 0 ]
