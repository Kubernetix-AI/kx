#!/usr/bin/env bash
# check-install.sh: install kx the way the README says, in a clean home
# folder, and check that kx version prints the version just released.
#
# Usage: scripts/check-install.sh [--latest] <version>
#
#   1. curl -fsSL https://platform.kubernetix.ai/install.sh | KX_VERSION=<version> sh
#   2. with --latest, the same without KX_VERSION, which installs GitHub's
#      latest release. GitHub can take a little while to point "latest" at a
#      new release, so this is tried CHECK_INSTALL_TRIES times (default 12),
#      CHECK_INSTALL_SLEEP seconds apart (default 15).
#
# Each install runs with nothing from this environment but PATH, in a new
# HOME, into $HOME/bin. Prints PASS or FAIL for each; exits 1 if one failed.
# CHECK_INSTALL_URL replaces the installer's URL (for tests).
set -uo pipefail

URL="${CHECK_INSTALL_URL:-https://platform.kubernetix.ai/install.sh}"
TRIES="${CHECK_INSTALL_TRIES:-12}"
SLEEP="${CHECK_INSTALL_SLEEP:-15}"
FAILED=0
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

usage() {
  sed -n '5p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//' >&2
  exit 2
}

latest=false
version=""
while [ $# -gt 0 ]; do
  case "$1" in
    --latest) latest=true ;;
    -*) usage ;;
    *) [ -z "$version" ] || usage; version="${1#v}" ;;
  esac
  shift
done
[ -n "$version" ] || usage
[[ "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-rc\.(0|[1-9][0-9]*))?$ ]] ||
  { echo "check-install: \"$version\" isn't a kx version (X.Y.Z or X.Y.Z-rc.N)" >&2; exit 2; }

# install [VERSION]: install kx into a new home folder, pinned to VERSION if
# given; sets LOG, GOT (what kx version printed) and GOT_VERSION.
install() {
  local HOME_DIR
  HOME_DIR="$(mktemp -d "$WORK/home.XXXXXX")"
  LOG="$HOME_DIR/install.log"
  GOT=""
  GOT_VERSION=""
  local envs=(HOME="$HOME_DIR" PATH="$PATH" KX_INSTALL_DIR="$HOME_DIR/bin")
  [ -z "${1:-}" ] || envs+=(KX_VERSION="$1")
  # shellcheck disable=SC2016 # $1 is the inner shell's argument
  env -i "${envs[@]}" bash -c 'set -o pipefail; curl -fsSL --proto "=https,file" "$1" | sh' install "$URL" >"$LOG" 2>&1 || return 1
  GOT="$("$HOME_DIR/bin/kx" version 2>&1)" || return 1
  GOT_VERSION="$("$HOME_DIR/bin/kx" version --json 2>/dev/null | jq -r .version)"
  [ "$GOT_VERSION" = "$version" ] && [[ "$GOT" == "kx $version "* ]]
}

show_log() { sed 's/^/    /' "$LOG"; }

if install "$version"; then
  echo "PASS install KX_VERSION=$version: kx version prints $GOT"
else
  FAILED=1
  echo "FAIL install KX_VERSION=$version: kx version prints ${GOT:-nothing}; want kx $version"
  show_log
fi

if $latest; then
  for ((i = 1; i <= TRIES; i++)); do
    if install; then
      echo "PASS install latest: kx version prints $GOT"
      break
    fi
    if [ "$i" -eq "$TRIES" ]; then
      FAILED=1
      echo "FAIL install latest: after $TRIES tries the latest release installs kx ${GOT_VERSION:-nothing}, not $version"
      show_log
      break
    fi
    echo "Try $i: the latest release installed kx ${GOT_VERSION:-nothing}, not $version; trying again in ${SLEEP}s"
    sleep "$SLEEP"
  done
fi

[ "$FAILED" -eq 0 ]
