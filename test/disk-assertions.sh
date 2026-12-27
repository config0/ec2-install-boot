# Assertions for shell tests on temporary boot disks.
expect_rc() {
  local name=$1 want_rc=$2
  shift 2
  local rc
  set +e
  ( "$@" ) >/dev/null 2>&1
  rc=$?
  set -e
  if [ "$rc" != "$want_rc" ]; then
    echo "FAIL: $name expected rc $want_rc got $rc"
    failures=$((failures + 1))
    return
  fi
  echo "PASS: $name rc=$want_rc"
  pass=$((pass + 1))
}

expect_out() {
  local name=$1 want=$2
  shift 2
  local out rc
  set +e
  out=$("$@" 2>&1)
  rc=$?
  set -e
  if [ "$rc" != 0 ]; then
    echo "FAIL: $name expected success got rc $rc: $out"
    failures=$((failures + 1))
    return
  fi
  if [ "$out" != "$want" ]; then
    echo "FAIL: $name expected output <<$want>> got <<$out>>"
    failures=$((failures + 1))
    return
  fi
  echo "PASS: $name -> $want"
  pass=$((pass + 1))
}

expect_die() {
  local name=$1 needle=${2:-}
  shift 2
  local out rc
  set +e
  out=$("$@" 2>&1)
  rc=$?
  set -e
  if [ "$rc" = 0 ]; then
    echo "FAIL: $name expected die got success"
    failures=$((failures + 1))
    return
  fi
  if [ -n "$needle" ] && ! grep -Fq "$needle" <<< "$out"; then
    echo "FAIL: $name expected die containing $needle"
    echo "$out"
    failures=$((failures + 1))
    return
  fi
  echo "PASS: $name dies${needle:+ ($needle)}"
  pass=$((pass + 1))
}
