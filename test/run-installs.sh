#!/bin/bash
# Unit tests for run_installs and run_script_builtin. Temp fixtures only; no QEMU, no real disks.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
lib=$repo/stage0/rootfs/usr/local/lib/ec2-install-boot
boot_disk_sh=$repo/rootfs/usr/local/lib/ec2-install-boot/boot-disk.sh
install_disk_sh=$lib/install-disk.sh
disk0=$(mktemp -d)
pass=0
failures=0

cleanup() {
  chmod -R u+rwx "$disk0" "$work" 2>/dev/null || true
  rm -rf "$disk0" "$work"
}
trap cleanup EXIT

say() { :; }
die() { echo "die: $*" >&2; exit 1; }
sleep() { :; }
value() { sed -n "s/^$1=//p" <<< "$state"; }

s3_fail_at=
s3_fail_once_done=
enable_completion_supersede=
enable_completion_show_75_after_boundary=
cancel_on_completion_retry=

calls=()
s3_calls=()
request_at=2026-12-26T12:00:00.123456789Z
request_at_new=2026-12-26T13:00:00.000000000Z
show_state=

commit_show() {
  printf '%s' "$show_state" > "$work/show.state"
}

write_invoke_lib() {
  cat > "$work/invoke-lib.sh" <<EOF
set -euo pipefail
disk0='$disk0'
say() { :; }
die() { echo "die: \$*" >&2; exit 1; }
value() { sed -n "s/^\$1=//p" <<< "\$state"; }
# shellcheck source=/dev/null
. '$lib/stage0.sh'
work='$work'
memory_status() { :; }
stopping() { [ -f "\$work/stopping" ]; }
ec2-install-boot() {
  case "\$1 \$2" in
    "self show") cat '$work/show.state' ;;
    *) die "unexpected ec2-install-boot: \$*"; ;;
  esac
}
# shellcheck source=/dev/null
. '$boot_disk_sh'
# shellcheck source=/dev/null
. '$install_disk_sh'
install_builtin() {
  [ "\${install_device[\$1]}" = "$work/device-\${1#disk}" ] || die "wrong device"
  echo install_builtin "\$1" >> "$work/child-calls"
  current_owner > "\$disk0/\$1/owner"
  printf 'from-script\n' > "\$disk0/\$1/image"
}
EOF
}

# shellcheck source=/dev/null
. "$lib/stage0.sh"
work=$(mktemp -d)
# shellcheck source=/dev/null
. "$boot_disk_sh"
# shellcheck source=/dev/null
. "$install_disk_sh"
real_complete_install_request=$(declare -f complete_install_request)
. "$repo/test/disk-assertions.sh"

stopping() { [ -f "$work/stopping" ]; }

log_call() { echo "$*" >> "$work/calls-log"; calls+=("$*"); }
memory_status() { log_call "memory_status $*"; }
begin_install() { log_call "begin_install $1"; rm -f "$disk0/$1/image" "$disk0/$1/owner"; }
complete_install_request_mock() {
  log_call "complete_install_request $1"
  s3_calls+=("complete_install_request $1")
  echo "complete_install_request $1" >> "$work/s3-log"
  case $1 in
    disk1) show_state=$(sed 's/^DISK1_INSTALL=yes/DISK1_INSTALL=no/' <<< "$show_state") ;;
    disk2) show_state=$(sed 's/^DISK2_INSTALL=yes/DISK2_INSTALL=no/' <<< "$show_state") ;;
  esac
  commit_show
}
complete_install_request() { complete_install_request_mock "$@"; }
install_builtin() {
  log_call "install_builtin $1"
  current_owner > "$disk0/$1/owner"
  printf 'img-%s\n' "$1" > "$disk0/$1/image"
}

mock_self_status() {
  shift 2
  echo "self status $*" >> "$work/status-log"
  if [ "$1" = runs ]; then
    printf '%s\n' "${EIB_RUNS_SINCE:-}" >>"$work/runs-since-log"
  fi
  if [ "${boundary_status_fail_remaining:-0}" -gt 0 ]; then
    boundary_status_fail_remaining=$((boundary_status_fail_remaining - 1))
    [ -n "${enable_completion_supersede:-}" ] && : >"$work/supersede-on-show"
    [ -n "${enable_completion_show_75_after_boundary:-}" ] && : >"$work/show-75-once"
    return 1
  fi
  return 0
}

# The record of an install in S3. Both the calls and the state of the disk at that moment count.
mock_record() {
  local n
  if [ "$*" = "${record_fail_at:-}" ] && [ "${record_fail_code:-0}" != 0 ]; then
    n=$record_fail_code
    [ "$n" != 75 ] || [ ! -e "$work/record-failed" ] || n=0
    : >"$work/record-failed"
    [ "$n" = 0 ] || return "$n"
  fi
  case $2 in
    delete) echo "forget $3 image=$(cat "$disk0"/disk1/image 2>/dev/null || true)" >>"$work/record-log" ;;
    installed) echo "record $3 $(cat "$4") image=$(cat "$disk0/$3/image")" >>"$work/record-log" ;;
  esac
}

ec2-install-boot() {
  case "$1 $2" in
    "self show") cat "$work/show.state" ;;
    "self status") mock_self_status "$@" ;;
    "self installed") mock_record "$@" ;;
    "self delete")
      [[ $3 = */installed.json ]] || die "unexpected ec2-install-boot: $*"
      mock_record "$@" ;;
    *) die "unexpected ec2-install-boot: $*" ;;
  esac
}

base_state() {
  state=$'INSTANCE_ID=i-test\nROLE_ID=role-7b382c\nHOLD=no\nBOOT=disk0\nPROBLEM=\nNEXTBOOT=\n'
  state+="REQUEST_AT=$request_at"$'\n'
  state+=$'DISK1_INSTALL=no\nDISK1_BROKEN=\nDISK1_STAGE0_SCRIPTS=\nDISK1_STAGE2_SCRIPTS=\n'
  state+=$'DISK1_STAGE1_IMAGE=s1-disk1\nDISK1_STAGE2_IMAGE=s2-disk1\nDISK1_TRANSITION=switchroot\nDISK1_KERNEL_OPTIONS=\n'
  state+=$'DISK2_INSTALL=no\nDISK2_BROKEN=\nDISK2_STAGE0_SCRIPTS=\nDISK2_STAGE2_SCRIPTS=\n'
  state+=$'DISK2_STAGE1_IMAGE=s1-disk2\nDISK2_STAGE2_IMAGE=s2-disk2\nDISK2_TRANSITION=switchroot\nDISK2_KERNEL_OPTIONS=\n'
  state+=$'DISK1_INSTALL_ID=id-disk1\nDISK2_INSTALL_ID=id-disk2\n'
}

patch_state() {
  state=$(sed "s/^${1}=.*/${1}=${2}/" <<< "$state")
  show_state=$state
  commit_show
}

reset_fixture() {
  base_state
  show_state=$state
  complete_install_request() { complete_install_request_mock "$@"; }
  calls=()
  s3_calls=()
  install_device=()
  memory_disk0_mounted=yes
  boundary_status_fail_remaining=0
  s3_fail_at=
  s3_fail_once_done=
  record_fail_at=
  record_fail_code=0
  enable_completion_supersede=
  enable_completion_show_75_after_boundary=
  cancel_on_completion_retry=
  rm -rf "${disk0:?}"/* "${work:?}"/*
  mkdir -p "$disk0/disk1" "$disk0/disk2"
  for file in "$disk0"/disk{1,2}/stage1-{vmlinuz,initrd.img}; do echo payload > "$file"; done
  printf '2026-06-01T12:00:00Z\n' >"$work/runs-since"
  : >"$work/s3-log"
  : >"$work/calls-log"
  rm -f "$work/status-log" "$work/sentinel-ran" \
    "$work/runs-published" "$work/runs-since-log" "$work/show-75-once" "$work/supersede-on-show"
  memory_reset_install_cancel_observed
  commit_show
}

enable_s3_stub() {
  cancel_after_disk1_s3=
  s3_fail_once_done=
  eval "$real_complete_install_request"
  ec2-install-boot() {
    local full=$*
    if [ -n "${s3_fail_at:-}" ] && [ "$full" = "$s3_fail_at" ] && [ -z "${s3_fail_once_done:-}" ]; then
      s3_fail_once_done=yes
      echo "$full" >> "$work/s3-log"
      return 75
    fi
    case "$1 $2" in
      "self show")
        if [ -f "$work/supersede-on-show" ]; then
          rm -f "$work/supersede-on-show"
          show_state=$(sed "s/^REQUEST_AT=.*/REQUEST_AT=$request_at_new/" < "$work/show.state")
          commit_show
        fi
        if [ -f "$work/show-75-once" ]; then
          rm -f "$work/show-75-once"
          echo "self show" >> "$work/s3-log"
          return 75
        fi
        if [ -n "${cancel_on_completion_retry:-}" ] && [ -n "${s3_fail_once_done:-}" ]; then
          show_state=$(sed "s/^REQUEST_AT=.*/REQUEST_AT=$request_at_new/" < "$work/show.state")
          commit_show
        fi
        cat "$work/show.state" ;;
      "self installed") mock_record "$@" ;;
      "self delete")
        if [[ $3 = */installed.json ]]; then
          mock_record "$@"
          return
        fi
        case $3 in
          */disk1/install)
            show_state=$(sed 's/^DISK1_INSTALL=yes/DISK1_INSTALL=no/' < "$work/show.state")
            if [ -n "${cancel_after_disk1_s3:-}" ]; then
              show_state=$(sed "s/^REQUEST_AT=.*/REQUEST_AT=$request_at_new/" <<< "$show_state")
            fi
            ;;
          */disk2/install) show_state=$(sed 's/^DISK2_INSTALL=yes/DISK2_INSTALL=no/' < "$work/show.state") ;;
          */nextboot) show_state=$(sed 's/^NEXTBOOT=.*/NEXTBOOT=/' < "$work/show.state") ;;
        esac
        commit_show
        echo "self delete $3" >> "$work/s3-log"
        ;;
      "self boot")
        [ "${EIB_SELF_BOOT_INSTALL_COMPLETE:-}" = "$request_at" ] ||
          die "self boot without install-complete guard"
        echo "self boot $3" >> "$work/s3-log"
        ;;
      "self status") mock_self_status "$@" ;;
      *) die "unexpected ec2-install-boot: $*" ;;
    esac
  }
}

set_requested() {
  local diskN=$1 n
  n=${diskN#disk}
  patch_state "DISK${n}_INSTALL" yes
  show_state=$state
  install_device[$diskN]=$work/device-$n
  mkdir -p "$work/$diskN/stage0.d"
  echo "identity-$diskN" > "$work/$diskN/installation.json"
}

write_script() {
  local diskN=$1 name=$2 body=$3
  printf '#!/bin/bash\n%s\n' "$body" > "$work/$diskN/stage0.d/$name"
  chmod 755 "$work/$diskN/stage0.d/$name"
}

write_builtin_script() {
  local diskN=$1 name=$2 eib_disk=${3:-}
  write_invoke_lib
  write_script "$diskN" "$name" "${eib_disk:+EIB_DISK=$eib_disk}
# shellcheck source=/dev/null
. '$work/invoke-lib.sh'
run_script_builtin"
}

# Record the completed image before removing its install marker or asking S3 to boot it.
reset_fixture
set_requested disk1
set_requested disk2
run_installs
if [ "${calls[*]}" = "memory_status runs begin_install disk1 install_builtin disk1 complete_install_request disk1 memory_status runs begin_install disk2 install_builtin disk2 memory_status runs yes complete_install_request disk2" ] &&
  [ "${s3_calls[*]}" = "complete_install_request disk1 complete_install_request disk2" ] &&
  [ -s "$disk0/disk1/image" ] && [ -s "$disk0/disk2/image" ]; then
  echo "PASS: run_installs order builtin both disks"
  pass=$((pass + 1))
else
  echo "FAIL: run_installs order builtin both disks"
  echo "calls: ${calls[*]}"
  echo "s3: ${s3_calls[*]}"
  failures=$((failures + 1))
fi

# The old record is gone before the disk changes. The new one comes only after the disk is complete.
reset_fixture
set_requested disk1
printf 'old-img\n' > "$disk0/disk1/image"
run_installs
expect_out record_order $'forget instances/i-test/disk1/installed.json image=old-img\nrecord disk1 identity-disk1 image=img-disk1' cat "$work/record-log"

# S3 cannot be reached before the wipe: the boot loop tries again, and the old OS stays.
for code in 75 1; do
  reset_fixture
  set_requested disk1
  printf 'old-img\n' > "$disk0/disk1/image"
  record_fail_at='self delete instances/i-test/disk1/installed.json'
  record_fail_code=$code
  expect_rc "forget_fails_$code" "$code" run_installs
  expect_out "forget_fails_keeps_os_$code" old-img cat "$disk0/disk1/image"
done

# The record is written also when a newer request came in, because it says what is on the disk.
reset_fixture
set_requested disk1
enable_s3_stub
record_fail_at="self installed disk1 $work/disk1/installation.json"
record_fail_code=75
install_builtin_before=$(declare -f install_builtin)
install_builtin() {
  current_owner > "$disk0/$1/owner"
  printf 'img-%s\n' "$1" > "$disk0/$1/image"
  show_state=$(sed "s/^REQUEST_AT=.*/REQUEST_AT=$request_at_new/" < "$work/show.state")
  commit_show
}
expect_rc record_superseded 0 run_installs
eval "$install_builtin_before"
expect_out record_after_retry 'record disk1 identity-disk1 image=img-disk1' sed -n '$p' "$work/record-log"
expect_rc record_keeps_request 1 grep -q 'disk1/install$' "$work/s3-log"

# A role without the right to write the record stops the machine with the request still in S3.
reset_fixture
set_requested disk1
enable_s3_stub
record_fail_at="self installed disk1 $work/disk1/installation.json"
record_fail_code=1
expect_die record_denied "cannot record the install" run_installs
expect_rc record_denied_keeps_request 1 test -s "$work/s3-log"

# first custom script fails: disk2 never starts
reset_fixture
set_requested disk1
set_requested disk2
patch_state DISK1_STAGE0_SCRIPTS 'a.sh,b.sh'
write_script disk1 a.sh 'exit 1'
write_script disk1 b.sh ':'
expect_die first_script_fails "ended with status 1" run_installs
if [ "$(wc -l < "$work/calls-log")" = 2 ] &&
  [ "$(sed -n '1p' "$work/calls-log")" = "memory_status runs" ] &&
  [ "$(sed -n '2p' "$work/calls-log")" = "begin_install disk1" ] &&
  [ ! -s "$work/s3-log" ] && ! [ -e "$disk0/disk2/image" ]; then
  echo "PASS: run_installs fails first script"
  pass=$((pass + 1))
else
  echo "FAIL: run_installs fails first script"
  echo "calls: ${calls[*]}"
  failures=$((failures + 1))
fi

# second script fails
reset_fixture
set_requested disk1
patch_state DISK1_STAGE0_SCRIPTS 'a.sh,b.sh'
write_script disk1 a.sh ':'
write_script disk1 b.sh 'exit 2'
expect_die second_script_fails "ended with status 2" run_installs

# script succeeds but no completion marker
reset_fixture
set_requested disk1
patch_state DISK1_STAGE0_SCRIPTS noop.sh
write_script disk1 noop.sh ':'
expect_die missing_completion "completion marker" run_installs

# EIB_DISK scoping: wrong disk in run_script_builtin
reset_fixture
set_requested disk1
patch_state DISK1_STAGE0_SCRIPTS call.sh
write_builtin_script disk1 call.sh 2
expect_die eib_disk_scope "not active for disk2" run_installs

# built-in child installs with context files
reset_fixture
set_requested disk1
patch_state DISK1_STAGE0_SCRIPTS builtin.sh
write_builtin_script disk1 builtin.sh
run_installs
if [ ! -e "$work/active-disk" ] &&
  [ "${s3_calls[*]}" = "complete_install_request disk1" ] &&
  [ "$(cat "$disk0/disk1/image")" = from-script ] &&
  [ -f "$work/disk1/request.state" ] && [ -f "$work/disk1/device" ]; then
  echo "PASS: run_script_builtin via stage0 script"
  pass=$((pass + 1))
else
  echo "FAIL: run_script_builtin via stage0 script"
  failures=$((failures + 1))
fi

# A disk 2 script cannot replay the context of a completed disk 1.
reset_fixture
set_requested disk1
set_requested disk2
patch_state DISK1_STAGE0_SCRIPTS builtin.sh
patch_state DISK2_STAGE0_SCRIPTS wrong.sh
write_builtin_script disk1 builtin.sh
write_builtin_script disk2 wrong.sh 1
expect_die stale_disk_context "not active for disk1" run_installs
expect_out only_disk1_installed "install_builtin disk1" cat "$work/child-calls"
expect_out only_disk1_completed "complete_install_request disk1" cat "$work/s3-log"
expect_rc no_active_after_error 1 test -e "$work/active-disk"

reset_fixture
set_requested disk2
patch_state DISK2_STAGE0_SCRIPTS 'first.sh,builtin.sh'
write_script disk2 first.sh 'test "$EIB_DISK" = 2'
write_builtin_script disk2 builtin.sh
run_installs
expect_out disk2_inherited "install_builtin disk2" cat "$work/child-calls"
expect_rc no_active_after_success 1 test -e "$work/active-disk"

# shutdown during script: exit 0, no later disk, no S3
reset_fixture
set_requested disk1
set_requested disk2
patch_state DISK1_STAGE0_SCRIPTS halt.sh
write_script disk1 halt.sh "touch '$work/stopping'"
expect_rc shutdown_exit 0 run_installs
if [ ! -s "$work/s3-log" ] && ! grep -Fq 'begin_install disk2' "$work/calls-log" && [ ! -e "$work/active-disk" ]; then
  echo "PASS: run_installs shutdown"
  pass=$((pass + 1))
else
  echo "FAIL: run_installs shutdown"
  failures=$((failures + 1))
fi

# exit 75 preserved from script
reset_fixture
set_requested disk1
patch_state DISK1_STAGE0_SCRIPTS net.sh
write_script disk1 net.sh 'exit 75'
expect_rc script_retry 75 run_installs

# direct run_script_builtin: no S3
reset_fixture
set_requested disk1
write_install_context disk1
printf disk1 > "$work/active-disk"
EIB_DISK=1 run_script_builtin
if [ "${calls[*]}" = "install_builtin disk1" ] && [ "${#s3_calls[@]}" = 0 ]; then
  echo "PASS: run_script_builtin no S3"
  pass=$((pass + 1))
else
  echo "FAIL: run_script_builtin no S3"
  failures=$((failures + 1))
fi

bad_builtin() { EIB_DISK=3 run_script_builtin; }
expect_die builtin_bad_disk "EIB_DISK must be" bad_builtin

# Guard must not replace global state: fresh self show may differ on unchecked fields.
reset_fixture
set_requested disk1
preflight_stage2=s2-disk1
show_state=$(sed 's/^DISK1_STAGE2_IMAGE=.*/DISK1_STAGE2_IMAGE=s2-from-fresh-show/' < "$work/show.state")
commit_show
install_builtin() {
  [ "$(disk_setting disk1 STAGE2_IMAGE)" = "$preflight_stage2" ] ||
    die "built-in install used fresh show image, not preflight settings"
  log_call "install_builtin $1"
  current_owner > "$disk0/$1/owner"
  printf 'img-%s\n' "$1" > "$disk0/$1/image"
}
run_installs
if [ -s "$disk0/disk1/image" ] && grep -Fq 'install_builtin disk1' "$work/calls-log"; then
  echo "PASS: guard leaves preflight state for install"
  pass=$((pass + 1))
else
  echo "FAIL: guard leaves preflight state for install"
  failures=$((failures + 1))
fi

# Cancellation just before S3 cleanup: install finished, then a newer boot/disk0 request.
reset_fixture
set_requested disk1
enable_s3_stub
install_builtin() {
  log_call "install_builtin $1"
  current_owner > "$disk0/$1/owner"
  printf 'img-%s\n' "$1" > "$disk0/$1/image"
  show_state=$(sed "s/^REQUEST_AT=.*/REQUEST_AT=$request_at_new/" < "$work/show.state")
  commit_show
}
expect_rc cancel_before_cleanup 0 run_installs
if [ ! -s "$work/s3-log" ] && [ -s "$disk0/disk1/image" ] &&
  [ -f "$work/install-cancel-observed" ]; then
  echo "PASS: cancellation before cleanup leaves S3 untouched"
  pass=$((pass + 1))
else
  echo "FAIL: cancellation before cleanup"
  failures=$((failures + 1))
fi

# Cancellation after disk 1 in a pair: disk 2 never starts, newer request survives.
reset_fixture
set_requested disk1
set_requested disk2
enable_s3_stub
cancel_after_disk1_s3=yes
install_builtin() {
  log_call "install_builtin $1"
  current_owner > "$disk0/$1/owner"
  printf 'img-%s\n' "$1" > "$disk0/$1/image"
}
expect_rc cancel_before_disk2 0 run_installs
if [ -s "$disk0/disk1/image" ] && [ ! -e "$disk0/disk2/image" ] &&
  grep -Fq 'self delete instances/i-test/disk1/install' "$work/s3-log" &&
  ! grep -Fq 'begin_install disk2' "$work/calls-log" &&
  [ -f "$work/install-cancel-observed" ]; then
  echo "PASS: cancellation before disk2 leaves disk2 untouched"
  pass=$((pass + 1))
else
  echo "FAIL: cancellation before disk2"
  echo "s3: $(cat "$work/s3-log" 2>/dev/null || true)"
  echo "calls: $(cat "$work/calls-log" 2>/dev/null || true)"
  failures=$((failures + 1))
fi

# Another tool replaces only disk2/install while disk 1 installs. The files for disk 2 are of the old request, so
# disk 2 is not touched.
reset_fixture
set_requested disk1
set_requested disk2
enable_s3_stub
install_builtin() {
  log_call "install_builtin $1"
  current_owner > "$disk0/$1/owner"
  printf 'img-%s\n' "$1" > "$disk0/$1/image"
  show_state=$(sed 's/^DISK2_INSTALL_ID=.*/DISK2_INSTALL_ID=id-new/' < "$work/show.state")
  commit_show
}
expect_rc replaced_disk2_install 0 run_installs
expect_out replaced_disk2_untouched 'install_builtin disk1' grep install_builtin "$work/calls-log"
expect_rc replaced_disk2_keeps_record 1 grep -q disk2 "$work/record-log"

# Operator supersedes during a stage 0 script: parent recheck stops before sentinel or disk 2.
reset_fixture
set_requested disk1
set_requested disk2
patch_state DISK1_STAGE0_SCRIPTS 'cancel.sh,99-sentinel.sh'
write_script disk1 cancel.sh "sed -i 's/^REQUEST_AT=.*/REQUEST_AT=$request_at_new/' '$work/show.state'"
write_script disk1 99-sentinel.sh "touch '$work/sentinel-ran'"
expect_rc cancel_in_stage0_script 0 run_installs
if [ ! -s "$work/s3-log" ] && ! grep -Fq 'begin_install disk2' "$work/calls-log" &&
  [ ! -e "$work/active-disk" ] && [ ! -e "$work/sentinel-ran" ] &&
  [ -f "$work/install-cancel-observed" ]; then
  echo "PASS: cancel in stage0 script stops before disk2"
  pass=$((pass + 1))
else
  echo "FAIL: cancel in stage0 script"
  failures=$((failures + 1))
fi

# Built-in child sees a superseded request: nonzero exit, sentinel and S3 cleanup do not run.
reset_fixture
set_requested disk1
patch_state DISK1_STAGE0_SCRIPTS '50-builtin.sh,99-sentinel.sh'
write_invoke_lib
write_script disk1 50-builtin.sh "# shellcheck source=/dev/null
. '$work/invoke-lib.sh'
sed -i 's/^REQUEST_AT=.*/REQUEST_AT=$request_at_new/' '$work/show.state'
run_script_builtin"
write_script disk1 99-sentinel.sh "touch '$work/sentinel-ran'"
cat >> "$work/invoke-lib.sh" <<'CHILD_STUB'

install_builtin() {
  local target=$1
  assert_install_request_unchanged "$target"
  echo "install_builtin $target" >> "$work/child-calls"
  current_owner > "$disk0/$target/owner"
  printf 'from-script\n' > "$disk0/$target/image"
}
CHILD_STUB
expect_die cancel_during_builtin_child "ended with status 1" run_installs
if [ ! -s "$work/s3-log" ] && ! [ -e "$work/sentinel-ran" ] &&
  ! grep -Fq complete_install_request "$work/calls-log" &&
  [ -f "$work/install-cancel-observed" ]; then
  echo "PASS: cancel during builtin child stops before completion"
  pass=$((pass + 1))
else
  echo "FAIL: cancel during builtin child"
  echo "calls: $(cat "$work/calls-log" 2>/dev/null || true)"
  failures=$((failures + 1))
fi

# Dual install: one failed status publish then success before disk 1 install is removed.
reset_fixture
set_requested disk1
set_requested disk2
enable_s3_stub
: >"$work/runs-published"
boundary_status_fail_remaining=1
run_installs
boundary_a=$(grep '^self status runs disk0' "$work/status-log" | sed -n '1p')
boundary_b=$(grep '^self status runs disk0' "$work/status-log" | sed -n '2p')
header_a=$(sed -n '1p' "$work/runs-since-log")
header_b=$(sed -n '2p' "$work/runs-since-log")
if [ "$(grep -c '^self status runs disk0' "$work/status-log")" = 2 ] &&
  [ -n "$boundary_a" ] && [ "$boundary_a" = "$boundary_b" ] &&
  [ -n "$header_a" ] && [ "$header_a" = "$header_b" ] &&
  [ "$header_a" = "$(<"$work/disk2-since")" ] &&
  [ -f "$work/runs-published" ] && [ -f "$work/disk2-since" ] &&
  [ "$(grep -c '^begin_install disk1$' "$work/calls-log")" = 1 ] &&
  [ "$(grep -c '^install_builtin disk1$' "$work/calls-log")" = 1 ] &&
  grep -Fq 'self delete instances/i-test/disk1/install' "$work/s3-log" &&
  grep -Fq 'begin_install disk2' "$work/calls-log"; then
  echo "PASS: disk2 boundary retries status once"
  pass=$((pass + 1))
else
  echo "FAIL: disk2 boundary retries status once"
  echo "status: $(cat "$work/status-log" 2>/dev/null || true)"
  echo "since: $(cat "$work/runs-since-log" 2>/dev/null || true)"
  echo "calls: $(cat "$work/calls-log" 2>/dev/null || true)"
  failures=$((failures + 1))
fi

# Dual install: disk 2 phase status fails once, completion recheck self show fails once with 75, then finishes.
reset_fixture
set_requested disk1
set_requested disk2
patch_state NEXTBOOT disk1
show_state=$state
commit_show
enable_s3_stub
enable_completion_show_75_after_boundary=yes
boundary_status_fail_remaining=1
run_installs
if [ "$(grep -c '^self status runs disk0' "$work/status-log")" = 2 ] &&
  [ "$(grep -c '^self show$' "$work/s3-log")" = 1 ] &&
  [ "$(grep -c '^begin_install disk1$' "$work/calls-log")" = 1 ] &&
  [ "$(grep -c '^install_builtin disk1$' "$work/calls-log")" = 1 ] &&
  [ "$(grep -c '^begin_install disk2$' "$work/calls-log")" = 1 ] &&
  [ "$(grep -c '^install_builtin disk2$' "$work/calls-log")" = 1 ] &&
  [ -f "$work/disk2-since" ] &&
  [ "$(sed -n '2p' "$work/runs-since-log")" = "$(<"$work/disk2-since")" ] &&
  [ -f "$work/runs-published" ] &&
  grep -Fq 'self delete instances/i-test/disk1/install' "$work/s3-log" &&
  grep -Fq 'self delete instances/i-test/disk1/nextboot' "$work/s3-log" &&
  grep -Fq 'self delete instances/i-test/disk2/install' "$work/s3-log" &&
  grep -Fq 'self boot disk1' "$work/s3-log" &&
  awk '/self delete instances\/i-test\/disk1\/install/ {d1=NR}
       /self delete instances\/i-test\/disk1\/nextboot/ {n=NR}
       /self delete instances\/i-test\/disk2\/install/ {d2=NR}
       /self boot disk1/ {b=NR}
       END {exit(d1 && n && d2 && b && d1<n && n<d2 && d2<b ? 0 : 1)}' "$work/s3-log" &&
  awk '/^install_builtin disk1$/ {i1=NR} /^begin_install disk2$/ {b2=NR}
       END {exit(i1 && b2 && i1<b2 ? 0 : 1)}' "$work/calls-log" &&
  ! grep -Fq "REQUEST_AT=$request_at_new" "$work/show.state"; then
  echo "PASS: disk2 boundary retries show 75 once then completes both disks"
  pass=$((pass + 1))
else
  echo "FAIL: disk2 boundary retries show 75 once then completes both disks"
  echo "status: $(cat "$work/status-log" 2>/dev/null || true)"
  echo "s3: $(cat "$work/s3-log" 2>/dev/null || true)"
  echo "calls: $(cat "$work/calls-log" 2>/dev/null || true)"
  failures=$((failures + 1))
fi

# Dual install: both status publishes fail — markers stay, disk 2 never starts.
reset_fixture
set_requested disk1
set_requested disk2
enable_s3_stub
boundary_status_fail_remaining=2
expect_die boundary_status_twice "cannot publish status before disk 2 install" run_installs
if [ -s "$disk0/disk1/image" ] && [ ! -e "$disk0/disk2/image" ] &&
  ! grep -Fq 'self delete instances/i-test/disk1/install' "$work/s3-log" &&
  ! grep -Fq 'begin_install disk2' "$work/calls-log" &&
  [ "$(grep -c '^self status runs disk0' "$work/status-log")" = 2 ]; then
  echo "PASS: disk2 boundary dies without cleanup or disk2 wipe"
  pass=$((pass + 1))
else
  echo "FAIL: disk2 boundary dies without cleanup or disk2 wipe"
  echo "s3: $(cat "$work/s3-log" 2>/dev/null || true)"
  echo "calls: $(cat "$work/calls-log" 2>/dev/null || true)"
  failures=$((failures + 1))
fi

# After complete_os, a one-shot S3 75 retries locally and does not exit 75 to the boot loop.
reset_fixture
set_requested disk1
enable_s3_stub
s3_fail_at="self delete instances/i-test/disk1/install"
run_installs
if [ "$(grep -c '^begin_install disk1$' "$work/calls-log")" = 1 ] &&
  [ "$(grep -c '^install_builtin disk1$' "$work/calls-log")" = 1 ] &&
  grep -Fq 'self delete instances/i-test/disk1/install' "$work/s3-log" &&
  [ -s "$disk0/disk1/image" ]; then
  echo "PASS: completion retries install delete without re-wipe"
  pass=$((pass + 1))
else
  echo "FAIL: completion retries install delete without re-wipe"
  echo "calls: $(cat "$work/calls-log" 2>/dev/null || true)"
  echo "s3: $(cat "$work/s3-log" 2>/dev/null || true)"
  failures=$((failures + 1))
fi

# Cancellation during completion retry leaves disk installed and skips boot.
reset_fixture
set_requested disk1
patch_state NEXTBOOT disk1
show_state=$state
commit_show
enable_s3_stub
s3_fail_at="self delete instances/i-test/disk1/install"
cancel_on_completion_retry=yes
expect_rc cancel_during_completion_s3 0 run_installs
if [ -s "$disk0/disk1/image" ] && ! grep -Fq 'self boot' "$work/s3-log" &&
  [ "$(grep -c '^begin_install disk1$' "$work/calls-log")" = 1 ] &&
  [ -f "$work/install-cancel-observed" ]; then
  echo "PASS: cancel during completion retry leaves one install"
  pass=$((pass + 1))
else
  echo "FAIL: cancel during completion retry"
  echo "s3: $(cat "$work/s3-log" 2>/dev/null || true)"
  failures=$((failures + 1))
fi

# completion recheck failure on a second disk publish boundary stops without disk2 wipe.
reset_fixture
set_requested disk1
set_requested disk2
enable_s3_stub
enable_completion_supersede=yes
boundary_status_fail_remaining=1
expect_rc superseded_status_recheck 0 run_installs
if [ ! -e "$disk0/disk2/image" ] &&
  ! grep -Fq 'self delete instances/i-test/disk1/install' "$work/s3-log" &&
  [ "$(grep -c '^begin_install disk1$' "$work/calls-log")" = 1 ] &&
  [ -f "$work/install-cancel-observed" ]; then
  echo "PASS: superseded status recheck stops before disk2"
  pass=$((pass + 1))
else
  echo "FAIL: superseded status recheck stops before disk2"
  failures=$((failures + 1))
fi

echo "run-installs.sh: $pass passed, $failures failed"
[ "$failures" = 0 ]
