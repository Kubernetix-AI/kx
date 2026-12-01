#!/usr/bin/env bash
# Tests for scripts/check-install.sh, with a fake install.sh served from a
# file:// URL, so they need no network.
set -euo pipefail

SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)/scripts/check-install.sh"
TMP="$(mktemp -d)"
TMP="$(cd "$TMP" && pwd -P)"
trap 'rm -rf "$TMP"' EXIT
PASSED=0
FAILED=0

ok() {
  PASSED=$((PASSED + 1))
  printf 'ok   %s\n' "$1"
}
not_ok() {
  FAILED=$((FAILED + 1))
  printf 'FAIL %s\n' "$1"
  shift
  local line
  for line in "$@"; do printf '     %s\n' "$line"; done
}
expect_eq() { # NAME WANT GOT
  if [ "$2" = "$3" ]; then ok "$1"; else not_ok "$1" "want: $2" "got:  $3"; fi
}
expect_in() { # NAME NEEDLE FILE
  if grep -qF -- "$2" "$3"; then ok "$1"; else not_ok "$1" "missing: $2" "in $3:" "$(cat "$3")"; fi
}

# The fake installer installs a kx that reports KX_VERSION, or without it
# the "latest" version, which is $LATEST_FILE's first line until it has
# been asked $LAG_FILE times, then its second line.
cat >"$TMP/install.sh" <<'EOF'
#!/bin/sh
set -eu
[ -z "${GITHUB_TOKEN:-}" ] || { echo "the installer saw GITHUB_TOKEN" >&2; exit 1; }
[ -z "${KX_INSTALL_STATE:-}" ] || { echo "the installer saw the test's environment" >&2; exit 1; }
state="__STATE__"
if [ -n "${KX_VERSION:-}" ] && [ ! -e "$state/ignore-pin" ]; then
  v="$KX_VERSION"
else
  n=$(cat "$state/asked" 2>/dev/null || echo 0)
  n=$((n + 1))
  echo "$n" >"$state/asked"
  if [ "$n" -le "$(cat "$state/lag")" ]; then v=$(sed -n 1p "$state/latest"); else v=$(sed -n 2p "$state/latest"); fi
fi
[ "$v" != 9.9.9 ] || { echo "Error: kx $v doesn't exist" >&2; exit 1; }
dir="${KX_INSTALL_DIR:-$HOME/.local/bin}"
mkdir -p "$dir"
printf '#!/bin/sh\nif [ "${1:-}" = version ] && [ "${2:-}" = --json ]; then printf %s; else echo "kx %s (abc, now, linux/amd64)"; fi\n' \
  "'{\"version\":\"$v\"}\\n'" "$v" >"$dir/kx"
chmod +x "$dir/kx"
echo "Installed kx $v to $dir/kx"
EOF

# check NAME LAG LATEST1 LATEST2 ARG...: run check-install.sh with a fake
# installer whose latest release is LATEST1 for LAG requests, then LATEST2.
check() {
  local name="$1" lag="$2" l1="$3" l2="$4"
  shift 4
  local state="$TMP/$name.state"
  mkdir -p "$state"
  echo "$lag" >"$state/lag"
  printf '%s\n%s\n' "$l1" "$l2" >"$state/latest"
  sed "s|__STATE__|$state|" "$TMP/install.sh" >"$state/install.sh"
  local rc=0
  KX_INSTALL_STATE=leak GITHUB_TOKEN=leak CHECK_INSTALL_URL="file://$state/install.sh" CHECK_INSTALL_TRIES=3 CHECK_INSTALL_SLEEP=0 \
    bash "$SCRIPT" "$@" >"$TMP/$name.out" 2>&1 || rc=$?
  echo "$rc" >"$TMP/$name.rc"
}

check pinned 0 1.2.3 1.2.3 1.2.3
expect_eq "a pinned install of the release passes" 0 "$(cat "$TMP/pinned.rc")"
expect_in "a pinned install says what it checked" "PASS install KX_VERSION=1.2.3: kx version prints kx 1.2.3" "$TMP/pinned.out"

check latest 0 1.2.3 1.2.3 --latest 1.2.3
expect_eq "an install of the latest release passes" 0 "$(cat "$TMP/latest.rc")"
expect_in "the latest install is checked too" "PASS install latest: kx version prints kx 1.2.3" "$TMP/latest.out"

check lag 2 1.2.2 1.2.3 --latest 1.2.3
expect_eq "latest is retried while GitHub catches up" 0 "$(cat "$TMP/lag.rc")"
expect_in "a retry says what it got" "the latest release installed kx 1.2.2, not 1.2.3; trying again" "$TMP/lag.out"

check stuck 9 1.2.2 1.2.3 --latest 1.2.3
expect_eq "latest that never catches up fails" 1 "$(cat "$TMP/stuck.rc")"
expect_in "latest that never catches up says so" "FAIL install latest: after 3 tries the latest release installs kx 1.2.2, not 1.2.3" "$TMP/stuck.out"

check rc 0 1.2.2 1.2.2 1.3.0-rc.1
expect_eq "a release candidate is checked pinned only" 0 "$(cat "$TMP/rc.rc")"
if grep -q "install latest" "$TMP/rc.out"; then not_ok "a release candidate isn't checked as latest"; else ok "a release candidate isn't checked as latest"; fi

mkdir -p "$TMP/wrong.state" && touch "$TMP/wrong.state/ignore-pin"
check wrong 0 1.2.3 1.2.3 1.2.4
expect_eq "an installer that installs another version fails" 1 "$(cat "$TMP/wrong.rc")"
expect_in "an installer that installs another version says which" "FAIL install KX_VERSION=1.2.4: kx version prints kx 1.2.3 (abc, now, linux/amd64); want kx 1.2.4" "$TMP/wrong.out"

check missing 0 1.2.3 1.2.3 9.9.9
expect_eq "a failing installer fails the check" 1 "$(cat "$TMP/missing.rc")"
expect_in "a failing installer's output is shown" "kx 9.9.9 doesn't exist" "$TMP/missing.out"

if bash "$SCRIPT" >"$TMP/usage.out" 2>&1; then not_ok "no version is a usage error"; else expect_in "no version is a usage error" "Usage: scripts/check-install.sh" "$TMP/usage.out"; fi
if bash "$SCRIPT" "1.2.3;id" >"$TMP/bad.out" 2>&1; then not_ok "a version that isn't one is refused"; else expect_in "a version that isn't one is refused" "isn't a kx version" "$TMP/bad.out"; fi

printf '\n%d passed, %d failed\n' "$PASSED" "$FAILED"
[ "$FAILED" -eq 0 ]
