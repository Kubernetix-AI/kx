#!/usr/bin/env bash
# e2e.sh: run a kx binary against the real Kubernetix and check what it does.
#
# Usage: scripts/e2e.sh run <kx>       deploy, configure, roll back and read the e2e app
#        scripts/e2e.sh cleanup <kx>   put the app back: live, one replica, no e2e variable
#
# Environment:
#   KX_TOKEN            an API token limited to the e2e app, with Deploy, Read,
#                       Push images and Configure (never printed)
#   KX_E2E_APP          the app to deploy, which must already exist
#   KX_ORG              the token's organization (checked when set)
#   KX_E2E_RUN          a unique ID for this run, digits and dots (default:
#                       GITHUB_RUN_ID.GITHUB_RUN_ATTEMPT, else the time)
#   KX_E2E_WORK         a folder for the run's files (default: a new temporary one)
#   KX_E2E_TIMEOUT      how long each deploy may take (default: 8m)
#   KX_E2E_BASE_IMAGE   the image the test sites are built on, also deployed as
#                       it is (its page says "Welcome to nginx")
#
# A run deploys 5 times with kx 1.2 (the written Dockerfile, the build,
# kx env set, kx scale 2 and kx rollback; kx env unset and kx scale 1 only
# save, and the rollback applies them), or 3 times with an older kx (an
# image, the build and kx rollback). It counts its deploys and says how many
# are left today.
#
# Every check prints one line, "PASS name: what happened", "FAIL name: ..." or
# "SKIP name: why". kx 1.2 added kx env, kx scale, version tags, --repository
# and writing a Dockerfile: a kx older than 1.2 skips those checks (a notice
# on GitHub), and a kx 1.2 or newer that lacks one fails. kx 1.4 added
# kx import, the same way. Once a check that changes the app fails, the later
# changes are skipped. The run exits 1 when any check failed. A token that
# expires within 14 days is a warning.
#
# kx import creates nothing here: the token can only deploy the e2e app, so
# the checks read a small file (--dry-run, --json), stop on the input it
# needs, and see --yes refused before anything is created. They need
# Kubernetix to import files for the token's organization (YAML_IMPORT, with
# e2e-gi42 on YAML_IMPORT_ORGS until it is on for everyone). Kubernetix keeps
# a copy of each file with secret and environment values removed; the file's
# values are random canaries, which kx must never print.
#
# kx runs as in "any other CI" (CI=true, GITHUB_ACTIONS unset): on GitHub
# Actions kx skips pull request runs on purpose, and gives every deploy of a
# workflow run the same idempotency key, so a second deploy would only report
# the first. Writing a Dockerfile runs kx outside CI, in a pseudo-terminal,
# because kx writes one only where a person sees it.
set -uo pipefail

E2E_VAR=KX_E2E_VAR
SECRET=s3cr3t
FEATURES_SINCE=1.2
IMPORT_SINCE=1.4
WARN_DAYS=14
PROMPT="Create one now?"

PASSED=0
FAILED=0
SKIPPED=0
DEPLOYS=0
LEFT_TODAY=""
BROKEN=""
ROWS=()

usage() {
  sed -n '2,4p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//' >&2
  exit 2
}

die() {
  echo "e2e: $*" >&2
  exit 2
}

# escape TEXT: TEXT as one line of a GitHub workflow command.
escape() {
  local s="$1"
  s="${s//'%'/%25}"
  s="${s//$'\r'/%0D}"
  s="${s//$'\n'/%0A}"
  printf '%s' "$s"
}

# annotate LEVEL STEP MESSAGE: an annotation on the run page, on GitHub only.
annotate() {
  [ "${GITHUB_ACTIONS:-}" = true ] || return 0
  printf '::%s title=e2e %s::%s\n' "$1" "$2" "$(escape "$3")"
}

row() { ROWS+=("| $1 | $2 | ${3//|/\\|} |"); }

pass() {
  PASSED=$((PASSED + 1))
  printf 'PASS %s: %s\n' "$1" "$2"
  row PASS "$1" "$2"
}

fail() {
  FAILED=$((FAILED + 1))
  printf 'FAIL %s: %s\n' "$1" "$2"
  annotate error "$1" "$2"
  row FAIL "$1" "$2"
}

skip() {
  SKIPPED=$((SKIPPED + 1))
  printf 'SKIP %s: %s\n' "$1" "$2"
  annotate notice "$1" "$2"
  row SKIP "$1" "$2"
}

warn() {
  printf 'WARN %s: %s\n' "$1" "$2"
  annotate warning "$1" "$2"
}

# fail_change STEP MESSAGE: a check that changes the app failed, so the
# later changes are skipped.
fail_change() {
  fail "$1" "$2"
  BROKEN="${BROKEN:-$1}"
}

# can_change STEP: whether STEP may change the app (no change failed yet).
can_change() {
  [ -z "$BROKEN" ] && return 0
  SKIPPED=$((SKIPPED + 1))
  printf 'SKIP %s: not run, because %s failed\n' "$1" "$BROKEN"
  row SKIP "$1" "not run, because $BROKEN failed"
  return 1
}

contains() { case "$1" in *"$2"*) return 0 ;; esac; return 1; }

# deployed: one more kx command that starts a deploy was run.
deployed() { DEPLOYS=$((DEPLOYS + 1)); }

# clean TEXT: TEXT without terminal colours and carriage returns.
clean() { printf '%s' "$1" | sed -E $'s/\x1b\\[[0-9;?]*[A-Za-z]//g; s/\r//g'; }

first_line() { printf '%s\n' "$1" | sed -n '/[^[:space:]]/{p;q;}'; }

last_line() { printf '%s\n' "$1" | sed '/^[[:space:]]*$/d' | tail -n 1; }

# version_at_least VERSION MAJOR.MINOR: whether VERSION's major.minor is at
# least MAJOR.MINOR (1.2.0-rc.1 counts as 1.2; "dev" as nothing).
version_at_least() {
  local v="${1#v}" want_major="${2%%.*}" want_minor="${2#*.}"
  [[ "$v" =~ ^([0-9]+)\.([0-9]+)\. ]] || return 1
  local major="${BASH_REMATCH[1]}" minor="${BASH_REMATCH[2]}"
  [ "$major" -gt "$want_major" ] || { [ "$major" -eq "$want_major" ] && [ "$minor" -ge "$want_minor" ]; }
}

# days_until TIME: whole days from now (KX_E2E_NOW, in Unix seconds, for
# tests) until the RFC 3339 TIME; -1 once it has passed.
days_until() {
  local end now
  end="$(date -u -d "$1" +%s 2>/dev/null)" || return 1
  now="${KX_E2E_NOW:-$(date -u +%s)}"
  if [ "$end" -le "$now" ]; then
    echo -1
  else
    echo $(((end - now) / 86400))
  fi
}

json() { jq -r "$1" <<<"$OUT" 2>/dev/null; }

# show STEP: print what kx printed for STEP, indented (and folded on GitHub).
show() {
  local f line
  [ "${GITHUB_ACTIONS:-}" = true ] && printf '::group::kx output: %s\n' "$1"
  for f in "$LOGS/$1.err" "$LOGS/$1.out"; do
    [ -s "$f" ] || continue
    while IFS= read -r line || [ -n "$line" ]; do
      printf '    %s\n' "${line//"$KX_TOKEN"/***}"
    done <"$f"
  done
  [ "${GITHUB_ACTIONS:-}" = true ] && echo '::endgroup::'
  return 0
}

# again RUNNER STEP ARG...: run kx with RUNNER, and again when Kubernetix
# answered "too many requests" (kx exits 5 and says so): a token may send
# 100 requests a minute, and a run's commands, one straight after another,
# can use them up. Kubernetix refuses such a request before doing anything,
# and kx waits out the limit by itself while a deploy goes live, so the
# command has changed nothing that running it again doesn't do the same
# way. It waits KX_E2E_RATE_SECONDS (20) and tries KX_E2E_RATE_TRIES (3)
# times in all; each wait is a WARN line.
again() {
  local runner="$1" try=1 tries="${KX_E2E_RATE_TRIES:-3}" wait="${KX_E2E_RATE_SECONDS:-20}"
  shift
  while :; do
    "$runner" "$@"
    if [ "$RC" -ne 5 ] || ! contains "$OUT$ERR" "too many requests" || [ "$try" -ge "$tries" ]; then
      return 0
    fi
    try=$((try + 1))
    warn "$1" "Kubernetix answered \"too many requests\"; waiting ${wait}s, then running kx ${2:-} again (try $try of $tries)"
    sleep "$wait"
  done
}

# kx_ci STEP ARG...: run the kx under test in the folder $HERE as "any
# other CI" would, without a terminal. Sets RC, OUT (standard output) and
# ERR (standard error).
kx_ci() { again kx_ci_once "$@"; }

kx_ci_once() {
  local step="$1"
  shift
  (cd "$HERE" && exec env -u GITHUB_ACTIONS -u GITLAB_CI -u BITBUCKET_BUILD_NUMBER CI=true \
    KX_CONFIG_DIR="$WORK/config" timeout 15m "$KX" "$@") </dev/null >"$LOGS/$step.out" 2>"$LOGS/$step.err"
  RC=$?
  OUT="$(cat "$LOGS/$step.out")"
  ERR="$(cat "$LOGS/$step.err")"
  show "$step"
}

# A pseudo-terminal for kx: runs the command, copies what it prints, and
# answers ANSWER once PROMPT has appeared. Exits with the command's code.
PTY_PY='
import os, pty, select, sys
prompt, answer, argv = sys.argv[1].encode(), sys.argv[2].encode(), sys.argv[3:]
pid, fd = pty.fork()
if pid == 0:
    os.execvp(argv[0], argv)
seen, answered, status = b"", False, None
while True:
    try:
        ready, _, _ = select.select([fd], [], [], 1.0)
    except InterruptedError:
        continue
    if ready:
        try:
            data = os.read(fd, 65536)
        except OSError:
            data = b""
        if not data:
            break
        os.write(1, data)
        if not answered:
            seen = (seen + data)[-65536:]
            if prompt in seen:
                os.write(fd, answer + b"\n")
                answered = True
        continue
    done, st = os.waitpid(pid, os.WNOHANG)
    if done:
        status = st
        break
if status is None:
    _, status = os.waitpid(pid, 0)
sys.exit(os.waitstatus_to_exitcode(status))
'

# kx_tty STEP ARG...: run the kx under test in the folder $HERE outside CI,
# on a pseudo-terminal, answering "y" to kx's offer to write a Dockerfile.
# Sets RC and OUT (everything kx printed, without colours).
kx_tty() { again kx_tty_once "$@"; }

kx_tty_once() {
  local step="$1"
  shift
  (cd "$HERE" && exec env -u GITHUB_ACTIONS -u GITLAB_CI -u BITBUCKET_BUILD_NUMBER -u CI TERM=dumb NO_COLOR=1 \
    KX_CONFIG_DIR="$WORK/config" timeout 15m python3 -c "$PTY_PY" "$PROMPT" y "$KX" "$@") \
    </dev/null >"$LOGS/$step.out" 2>"$LOGS/$step.err"
  RC=$?
  OUT="$(clean "$(cat "$LOGS/$step.out" "$LOGS/$step.err")")"
  ERR=""
  show "$step"
}

# kx's help is read whole before it is searched: under pipefail, a grep -q
# that stops at its first match can end kx with SIGPIPE, and the pipeline
# then fails although the match was found.
has_command() {
  local help
  help="$("$KX" "$1" --help 2>/dev/null)"
  grep -q "^  kx $1\( \|$\)" <<<"$help"
}
has_deploy_flag() {
  local help
  help="$("$KX" deploy --help 2>/dev/null)"
  grep -qE -- "^ +--$1 " <<<"$help"
}

# feature STEP WHAT PRESENT [SINCE]: whether to check a feature kx SINCE
# (default: kx 1.2) added. When the kx under test lacks it, prints SKIP
# (older than SINCE) or FAIL (SINCE or newer).
feature() {
  [ "$3" = yes ] && return 0
  local since="${4:-$FEATURES_SINCE}"
  if version_at_least "$KX_VERSION" "$since"; then
    fail "$1" "kx $KX_VERSION has no $2, which kx $since added"
  else
    skip "$1" "kx $KX_VERSION has no $2 (kx $since added it), so this check is skipped"
  fi
  return 1
}

# fetch URL: GET URL; sets CODE and BODY.
fetch() {
  local f="$WORK/body"
  : >"$f"
  CODE="$(curl -sS --max-time 20 -o "$f" -w '%{http_code}' "$1" 2>/dev/null)" || CODE=000
  BODY="$(cat "$f")"
}

# serves URL TEXT [absent]: wait until URL answers 200 with TEXT in its page
# (or, with "absent", without it).
serves() {
  local i
  for ((i = 1; i <= POLL_TRIES; i++)); do
    fetch "$1"
    if [ "$CODE" = 200 ]; then
      if [ "${3:-}" = absent ]; then ! contains "$BODY" "$2" && return 0; else contains "$BODY" "$2" && return 0; fi
    fi
    [ "$i" -lt "$POLL_TRIES" ] && sleep "$POLL_SECONDS"
  done
  return 1
}

# live STEP TEXT: the app's URL serves the page with TEXT.
live() {
  if [ -z "$APP_URL" ]; then
    fail_change "$1" "kx gave no URL for $APP"
  elif serves "$APP_URL" "$2"; then
    pass "$1" "$APP_URL answers 200 with the page this run deployed"
  else
    fail_change "$1" "$APP_URL answered $CODE without the page this run deployed (\"$2\")"
  fi
}

# git_repo DIR: make DIR a git repository with one commit of what's in it.
git_repo() {
  git -C "$1" init -q &&
    git -C "$1" add -A &&
    git -C "$1" -c user.name="kx e2e" -c user.email=kx-e2e@example.invalid commit -q -m "kx e2e $RUN"
}

setup() {
  KX="${1:-}"
  [ -n "$KX" ] || usage
  [ -x "$KX" ] || die "$KX isn't a kx this script can run."
  KX="$(cd "$(dirname "$KX")" && pwd -P)/$(basename "$KX")"
  [ -n "${KX_TOKEN:-}" ] || die "KX_TOKEN is empty. Set it to the e2e token (the KX_E2E_TOKEN secret)."
  APP="${KX_E2E_APP:-}"
  [ -n "$APP" ] || die "KX_E2E_APP is empty. Set it to the e2e app's name."
  RUN="${KX_E2E_RUN:-}"
  if [ -z "$RUN" ]; then
    if [ -n "${GITHUB_RUN_ID:-}" ]; then RUN="$GITHUB_RUN_ID.${GITHUB_RUN_ATTEMPT:-1}"; else RUN="$(date -u +%s)"; fi
  fi
  [[ "$RUN" =~ ^[1-9][0-9]*(\.[1-9][0-9]*)*$ ]] || die "KX_E2E_RUN must be numbers without leading zeros, joined by dots, like 123.1."
  WORK="${KX_E2E_WORK:-$(mktemp -d)}"
  mkdir -p "$WORK/logs" "$WORK/config" || die "can't create $WORK"
  WORK="$(cd "$WORK" && pwd -P)"
  LOGS="$WORK/logs"
  HERE="$WORK"
  TIMEOUT="${KX_E2E_TIMEOUT:-8m}"
  BASE_IMAGE="${KX_E2E_BASE_IMAGE:-nginx/nginx-unprivileged:1.30-alpine}"
  POLL_TRIES="${KX_E2E_POLL_TRIES:-18}"
  POLL_SECONDS="${KX_E2E_POLL_SECONDS:-5}"
  REPOSITORY="$APP-repository"
  VERSION_TAG="v0.0.0-e2e.$RUN"
  MARK="kx-e2e-$RUN"
  ORG="${KX_ORG:-}"
  APP_URL=""
  GENERATED=no
  ROLLED_BACK=no
  SAVED_ONE=no
  ROLLED_FROM=0
  BASE_PAGE="Welcome to nginx"
  BUILD_MARK="$MARK build"
  GEN_MARK="$MARK generated"
  KX_VERSION=unknown
  HAS_ENV=no HAS_SCALE=no HAS_TAG=no HAS_REPOSITORY=no HAS_IMPORT=no
  has_command env && HAS_ENV=yes
  has_command scale && HAS_SCALE=yes
  has_command import && HAS_IMPORT=yes
  has_deploy_flag tag && HAS_TAG=yes
  has_deploy_flag repository && HAS_REPOSITORY=yes
}

check_version() {
  kx_ci version version --json
  KX_VERSION="$(json '.version // empty')"
  if [ "$RC" -ne 0 ] || [ -z "$KX_VERSION" ]; then
    fail version "kx version --json exited $RC without a version"
    return 1
  fi
  pass version "kx $KX_VERSION ($(json '.commit // "unknown commit"')): kx env $HAS_ENV, kx scale $HAS_SCALE, version tags $HAS_TAG, --repository $HAS_REPOSITORY, kx import $HAS_IMPORT"
}

check_token() {
  kx_ci whoami whoami --json
  if [ "$RC" -ne 0 ]; then
    fail_change token "kx whoami exited $RC: $(first_line "$ERR")"
    return
  fi
  local org source expires ended days
  org="$(json '.orgs[0].org // empty')"
  source="$(json '.orgs[0].source // empty')"
  expires="$(json '.orgs[0].expires_at // empty')"
  ended="$(json '.orgs[0].ended // false')"
  if [ "$source" != env ]; then
    fail_change token "kx didn't use KX_TOKEN (its token came from: ${source:-nowhere})"
    return
  fi
  if [ -n "${KX_ORG:-}" ] && [ "$org" != "$KX_ORG" ]; then
    fail_change token "KX_TOKEN is for $org, not $KX_ORG"
    return
  fi
  ORG="$org"
  if [ -z "$expires" ]; then
    pass token "KX_TOKEN works for $org and never expires"
    return
  fi
  if ! days="$(days_until "$expires")"; then
    fail token "kx whoami gave an expiry that isn't a time: $expires"
    return
  fi
  if [ "$ended" = true ] || [ "$days" -lt 0 ]; then
    fail_change token "KX_TOKEN expired on ${expires%%T*}. A person must make a new one in the dashboard and save it as the KX_E2E_TOKEN secret (docs/RELEASING.md, \"The e2e tokens\")."
    return
  fi
  if [ "$days" -lt "$WARN_DAYS" ]; then
    warn token "KX_TOKEN expires on ${expires%%T*}, in $days days. A person must make a new one in the dashboard and save it as the KX_E2E_TOKEN secret (docs/RELEASING.md, \"The e2e tokens\")."
  fi
  pass token "KX_TOKEN works for $org and expires on ${expires%%T*}, in $days days"
}

check_mistyped_command() {
  kx_ci typo deplyo
  if [ "$RC" -eq 2 ] && contains "$ERR" "Did you mean: kx deploy" && [ -z "$OUT" ]; then
    pass mistyped-command "kx deplyo exits 2 and suggests kx deploy"
  else
    fail mistyped-command "kx deplyo exited $RC; want 2, nothing on standard output and \"Did you mean: kx deploy\" on standard error"
  fi
}

check_secret() {
  local rc1 leaked=no
  kx_ci secret env "API_KEY=$SECRET"
  rc1=$RC
  contains "$OUT$ERR" "$SECRET" && leaked=yes
  kx_ci secret-json env "API_KEY=$SECRET" --json
  contains "$OUT$ERR" "$SECRET" && leaked=yes
  if [ "$leaked" = yes ]; then
    fail secret-not-echoed "kx printed the value of kx env API_KEY=$SECRET"
  elif [ "$rc1" -ne 2 ] || [ "$RC" -ne 2 ]; then
    fail secret-not-echoed "kx env API_KEY=$SECRET exited $rc1 (with --json: $RC); want 2"
  else
    pass secret-not-echoed "kx env API_KEY=$SECRET exits 2 and never prints the value, also with --json"
  fi
}

check_quota() {
  can_change quota || return
  kx_ci status-before status --app "$APP" --json
  if [ "$RC" -ne 0 ] || [ "$(json .app)" != "$APP" ]; then
    fail_change quota "kx status --app $APP exited $RC: $(first_line "$ERR")"
    return
  fi
  APP_URL="$(json '.url // empty')"
  # The first site (written Dockerfile, or else an image), the build and
  # the rollback; kx env set and kx scale 2 deploy once each.
  local live used limit needed=3
  live="$(json '.live_version // 0')"
  [ "$HAS_ENV" = yes ] && needed=$((needed + 1))
  [ "$HAS_SCALE" = yes ] && needed=$((needed + 1))
  used="$(json '.deploys_today.used // 0')"
  limit="$(json '.deploys_today.limit // 0')"
  if [ "$limit" -gt 0 ] && [ $((limit - used)) -lt "$needed" ]; then
    fail_change quota "only $((limit - used)) of $limit deploys are left today in ${ORG:-the organization}; this run needs $needed"
    return
  fi
  if [ "$limit" -gt 0 ]; then
    pass quota "$APP is live at v$live; $((limit - used)) of $limit deploys left today, and this run makes up to $needed"
  else
    pass quota "$APP is live at v$live, with no daily deploy limit"
  fi
}

# check_deploy_image: when kx didn't write and deploy a Dockerfile, deploy
# an image that's already pushed (the image the test sites are built on), so
# that this run always has an earlier image to roll back to, even on a new
# app.
check_deploy_image() {
  [ "$GENERATED" = no ] || return 0
  can_change deploy-image || return
  HERE="$WORK"
  deployed
  kx_ci deploy-image deploy --app "$APP" --image "$BASE_IMAGE" --json --timeout "$TIMEOUT"
  if [ "$RC" -ne 0 ]; then
    fail_change deploy-image "kx deploy --image $BASE_IMAGE exited $RC: $(first_line "$ERR")"
    return
  fi
  local version
  version="$(json '.version // 0')"
  APP_URL="$(json '.url // empty')"
  if [ "$(json .image)" != "$BASE_IMAGE" ] || ! [ "$version" -gt 0 ] 2>/dev/null || [[ "$APP_URL" != https://* ]]; then
    fail_change deploy-image "kx deploy --image --json printed image $(json .image), version $version and URL $APP_URL; want $BASE_IMAGE, a version and an https URL"
    return
  fi
  pass deploy-image "kx deploy --image $BASE_IMAGE deployed v$version without building"
  live deploy-image-live "$BASE_PAGE"
}

check_no_dockerfile_in_ci() {
  SITE="$WORK/site"
  mkdir -p "$SITE"
  printf '<!doctype html>\n<title>kx e2e</title>\n<p>%s</p>\n' "$GEN_MARK" >"$SITE/index.html"
  if ! git_repo "$SITE"; then
    fail no-dockerfile-in-ci "couldn't make a git repository for the site"
    return
  fi
  HERE="$SITE"
  kx_ci no-dockerfile deploy --app "$APP" --timeout "$TIMEOUT"
  if [ "$RC" -eq 2 ] && contains "$ERR" Dockerfile && [ ! -e "$SITE/Dockerfile" ]; then
    pass no-dockerfile-in-ci "kx deploy in CI, in a folder without a Dockerfile, exits 2 without asking or writing one"
  else
    fail no-dockerfile-in-ci "kx deploy in CI, in a folder without a Dockerfile, exited $RC; want 2, a line about the Dockerfile, and no Dockerfile written"
  fi
}

check_generate() {
  can_change generate || return
  HERE="$SITE"
  kx_tty generate deploy --app "$APP" --timeout "$TIMEOUT"
  if ! contains "$OUT" "$PROMPT" && [ ! -e "$SITE/Dockerfile" ] && [ "$RC" -eq 2 ]; then
    feature generate "offer to write a Dockerfile" no
    return
  fi
  deployed
  if [ "$RC" -ne 0 ]; then
    fail_change generate "kx deploy on a terminal, in a folder without a Dockerfile, exited $RC: $(last_line "$OUT")"
    return
  fi
  if ! grep -q '^FROM ' "$SITE/Dockerfile" 2>/dev/null; then
    fail_change generate "kx deploy exited 0 but wrote no Dockerfile in the site's folder"
    return
  fi
  GENERATED=yes
  pass generate "kx deploy offered to write a Dockerfile ($(grep -m 1 '^FROM ' "$SITE/Dockerfile")), wrote it and deployed the site"
  live generate-live "$GEN_MARK"
}

check_deploy() {
  can_change deploy || return
  BUILD="$WORK/build"
  mkdir -p "$BUILD"
  printf 'FROM %s\nCOPY index.html /usr/share/nginx/html/index.html\nEXPOSE 8080\n' "$BASE_IMAGE" >"$BUILD/Dockerfile"
  printf '<!doctype html>\n<title>kx e2e</title>\n<p>%s</p>\n' "$BUILD_MARK" >"$BUILD/index.html"
  if ! git_repo "$BUILD" || ! git -C "$BUILD" -c user.name="kx e2e" -c user.email=kx-e2e@example.invalid tag -a "$VERSION_TAG" -m "kx e2e $RUN"; then
    fail_change deploy "couldn't make a tagged git repository to build"
    return
  fi
  local args=(deploy --app "$APP" --json --timeout "$TIMEOUT") repo="$APP"
  if [ "$HAS_REPOSITORY" = yes ]; then
    args+=(--repository "$REPOSITORY")
    repo="$REPOSITORY"
  fi
  HERE="$BUILD"
  deployed
  kx_ci deploy "${args[@]}"
  if [ "$RC" -ne 0 ]; then
    fail_change deploy "kx deploy exited $RC: $(first_line "$ERR")"
    return
  fi
  local version image
  version="$(json '.version // 0')"
  image="$(json '.image // empty')"
  APP_URL="$(json '.url // empty')"
  if [ "$(json .app)" != "$APP" ] || ! [ "$version" -gt 0 ] 2>/dev/null || [[ "$APP_URL" != https://* ]] || [ -z "$(json '.deployment_id // empty')" ]; then
    fail_change deploy "kx deploy --json printed no app, version, https URL or deployment ID: $(first_line "$OUT")"
    return
  fi
  if ! [[ "$image" =~ /${ORG}/${repo}@sha256:[0-9a-f]{64}$ ]]; then
    fail_change deploy "kx deploy deployed $image, not an image of $ORG/$repo by digest"
    return
  fi
  pass deploy "kx deploy built the Dockerfile, pushed $image and v$version is live"
  if feature repository "--repository" "$HAS_REPOSITORY"; then
    pass repository "kx deploy --repository $REPOSITORY pushed to $ORG/$REPOSITORY"
  fi
  if feature version-tag "version tags" "$HAS_TAG"; then
    local want="${VERSION_TAG#v}" commit
    commit="$(git -C "$BUILD" rev-parse HEAD | cut -c1-12)"
    if [ "$(json .version_tag)" = "$want" ] && [ "$(json '.tags[0]')" = "$commit" ] &&
      [ "$(jq -r --arg t "$want" 'any(.tags[]; . == $t)' <<<"$OUT" 2>/dev/null)" = true ]; then
      pass version-tag "the image was pushed as $commit and as $want, from the git tag $VERSION_TAG"
    else
      fail version-tag "the commit's git tag is $VERSION_TAG, but kx deploy --json says tags $(json -c '.tags' 2>/dev/null) and version_tag \"$(json .version_tag)\"; want $commit and $want"
    fi
  fi
  live deploy-live "$BUILD_MARK"
}

check_env() {
  feature env "kx env" "$HAS_ENV" || return
  HERE="$WORK"
  local value
  value="e2e-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
  can_change env-set || return
  deployed
  kx_ci env-set env set "$E2E_VAR=$value" --app "$APP" --json --timeout "$TIMEOUT"
  if contains "$OUT$ERR" "$value"; then
    fail_change env-set "kx env set printed the variable's value"
    return
  fi
  if [ "$RC" -ne 0 ] || [ "$(json .saved)" != true ] || [ "$(json .deployed)" != true ]; then
    fail_change env-set "kx env set $E2E_VAR=... exited $RC (saved: $(json .saved), deployed: $(json .deployed)): $(first_line "$ERR")"
    return
  fi
  pass env-set "kx env set $E2E_VAR=... saved it and deployed v$(json .version), without printing the value"
  kx_ci env-list env list --app "$APP" --json
  if [ "$RC" -eq 0 ] && [ "$(jq -r --arg n "$E2E_VAR" 'any(.names[]; . == $n)' <<<"$OUT" 2>/dev/null)" = true ] &&
    [ "$(json .values_hidden)" = true ] && ! contains "$OUT$ERR" "$value"; then
    pass env-list "kx env list --json names $E2E_VAR and hides the values"
  else
    fail env-list "kx env list --json exited $RC; want $E2E_VAR among the names, values_hidden true and no value"
  fi
  # Only saved: kx scale 2's deploy applies it.
  can_change env-unset || return
  kx_ci env-unset env unset "$E2E_VAR" --app "$APP" --no-deploy --json
  if [ "$RC" -ne 0 ] || [ "$(json .saved)" != true ] || [ "$(json .deployed)" != false ]; then
    fail_change env-unset "kx env unset $E2E_VAR --no-deploy exited $RC (saved: $(json .saved), deployed: $(json .deployed)): $(first_line "$ERR")"
    return
  fi
  kx_ci env-list-after env list --app "$APP" --json
  if [ "$RC" -ne 0 ] || [ "$(jq -r --arg n "$E2E_VAR" 'any(.names[]; . == $n)' <<<"$OUT" 2>/dev/null)" != false ]; then
    fail_change env-unset "after kx env unset, kx env list --json exited $RC and still names $E2E_VAR"
    return
  fi
  pass env-unset "kx env unset $E2E_VAR --no-deploy removed it without deploying; the next deploy applies it"
}

# replicas: sets REPLICAS to the replicas kx status says the app runs (or
# is starting).
replicas() {
  kx_ci status-replicas status --app "$APP" --json
  REPLICAS="$(json '.replicas.desired // .replicas.total // empty')"
}

check_scale() {
  feature scale "kx scale" "$HAS_SCALE" || return
  HERE="$WORK"
  local i got
  can_change scale-2 || return
  deployed
  kx_ci scale-2 scale 2 --app "$APP" --timeout "$TIMEOUT"
  if [ "$RC" -ne 0 ]; then
    fail_change scale-2 "kx scale 2 exited $RC: $(first_line "$ERR")"
    return
  fi
  if [ "$OUT" != "$APP_URL" ]; then
    fail_change scale-2 "standard output should be only the URL $APP_URL; it was: $(printf '%s' "$OUT" | tr '\n' ' ')"
    return
  fi
  got=""
  for ((i = 1; i <= POLL_TRIES; i++)); do
    replicas
    got="$REPLICAS"
    [ "$got" = 2 ] && break
    [ "$i" -lt "$POLL_TRIES" ] && sleep "$POLL_SECONDS"
  done
  if [ "$got" != 2 ]; then
    fail_change scale-2 "after kx scale 2, kx status --json says ${got:-no} replicas"
    return
  fi
  pass scale-2 "kx scale 2 deployed, printed only the URL, and kx status says $APP runs 2"

  # Only saved: kx rollback's deploy applies it (or else the cleanup).
  can_change scale-1 || return
  kx_ci scale-1 scale 1 --app "$APP" --no-deploy --json
  if [ "$RC" -ne 0 ] || [ "$(json .saved)" != true ] || [ "$(json .deployed)" != false ] || [ "$(json .replicas)" != 1 ]; then
    fail_change scale-1 "kx scale 1 --no-deploy exited $RC (saved: $(json .saved), deployed: $(json .deployed), replicas: $(json .replicas)): $(first_line "$ERR")"
    return
  fi
  SAVED_ONE=yes
  pass scale-1 "kx scale 1 --no-deploy saved 1 replica without deploying"
}

check_rollback() {
  can_change rollback || return
  HERE="$WORK"
  kx_ci status-before-rollback status --app "$APP" --json
  ROLLED_FROM="$(json '.live_version // 0')"
  deployed
  kx_ci rollback rollback --yes --app "$APP"
  if [ "$RC" -ne 0 ]; then
    fail_change rollback "kx rollback --yes exited $RC: $(first_line "$ERR")"
    return
  fi
  if [ "$OUT" != "$APP_URL" ]; then
    fail_change rollback "standard output should be only the URL $APP_URL; it was: $(printf '%s' "$OUT" | tr '\n' ' ')"
    return
  fi
  # The newest earlier version with another image: the site kx wrote a
  # Dockerfile for, or else the image deployed with --image.
  local want="$BASE_PAGE" what="the image deployed with --image"
  if [ "$GENERATED" = yes ]; then want="$GEN_MARK" what="the site kx wrote a Dockerfile for"; fi
  if serves "$APP_URL" "$want"; then
    ROLLED_BACK=yes
    pass rollback "kx rollback --yes put $what back as a new version, and printed only the URL"
  else
    fail_change rollback "after kx rollback, $APP_URL answered $CODE without $what (\"$want\")"
    return
  fi
  if [ "$SAVED_ONE" = yes ]; then
    replicas
    if [ "$REPLICAS" = 1 ]; then
      echo "NOTE rollback: the rollback applied the saved 1 replica"
    else
      echo "NOTE rollback: $APP runs ${REPLICAS:-an unknown number of} replicas after the rollback; the cleanup scales it to 1"
    fi
  fi
}

check_status() {
  HERE="$WORK"
  kx_ci status status --app "$APP" --json
  local live
  live="$(json '.live_version // 0')"
  if [ "$(json '.deploys_today.limit // 0')" -gt 0 ] 2>/dev/null; then
    LEFT_TODAY="$(($(json .deploys_today.limit) - $(json .deploys_today.used))) of $(json .deploys_today.limit)"
  fi
  # After a rollback, the version it made is live.
  local after=0
  [ "$ROLLED_BACK" = yes ] && after="$ROLLED_FROM"
  if [ "$RC" -eq 0 ] && [ "$(json .app)" = "$APP" ] && [ "$live" -gt "$after" ] 2>/dev/null && [ "$(json .url)" = "$APP_URL" ]; then
    pass status "kx status --json: $APP is live at v$live, $APP_URL"
  else
    fail status "kx status --json exited $RC: app $(json .app), live v$live (want newer than v$after), URL $(json .url) (want $APP_URL)"
  fi
}

check_logs() {
  HERE="$WORK"
  if [ -z "$APP_URL" ]; then
    fail logs "there's no URL to send a request to"
    return
  fi
  local path="$MARK-logs" i tries=$((POLL_TRIES + POLL_TRIES / 2))
  fetch "$APP_URL/$path"
  for ((i = 1; i <= tries; i++)); do
    kx_ci logs logs --app "$APP" --since 15m
    if [ "$RC" -ne 0 ]; then
      fail logs "kx logs exited $RC: $(first_line "$ERR")"
      return
    fi
    if contains "$OUT" "/$path"; then
      pass logs "kx logs shows the request this run sent to /$path"
      return
    fi
    [ "$i" -lt "$tries" ] && sleep "$POLL_SECONDS"
  done
  fail logs "kx logs exited 0 but never showed the request this run sent to /$path"
}

# import_file NAME CANARY: a Kubernetes file for kx import: a Deployment
# NAME with a plain variable, a secret from a Secret in the file (in data and
# in stringData) and one from a Secret that isn't (an input it needs). Every
# value is CANARY with a suffix.
import_file() {
  local name="$1" canary="$2"
  printf 'apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: %s\nspec:\n  replicas: 1\n' "$name"
  printf '  selector:\n    matchLabels:\n      app: %s\n  template:\n    metadata:\n      labels:\n        app: %s\n' "$name" "$name"
  printf '    spec:\n      containers:\n        - name: web\n          image: %s\n          ports:\n            - containerPort: 8080\n' "$BASE_IMAGE"
  printf '          env:\n            - name: LOG_LEVEL\n              value: %s-env\n' "$canary"
  printf '            - name: API_KEY\n              valueFrom:\n                secretKeyRef:\n                  name: %s-keys\n                  key: api-key\n' "$name"
  printf '            - name: SIGNING_KEY\n              valueFrom:\n                secretKeyRef:\n                  name: %s-keys\n                  key: signing-key\n' "$name"
  printf '            - name: DB_URL\n              valueFrom:\n                secretKeyRef:\n                  name: %s-db\n                  key: url\n' "$name"
  printf -- '---\napiVersion: v1\nkind: Secret\nmetadata:\n  name: %s-keys\n' "$name"
  printf 'data:\n  api-key: %s\nstringData:\n  signing-key: %s-string\n' "$(printf '%s-data' "$canary" | base64 | tr -d '\n')" "$canary"
}

# check_import: kx import with the e2e token, which can only deploy the e2e
# app: it reads a file and says what it would create, never printing a value
# from it, and creates nothing.
check_import() {
  feature import "kx import" "$HAS_IMPORT" "$IMPORT_SINCE" || return
  HERE="$WORK/import"
  if ! mkdir -p "$HERE"; then
    fail import "can't create $HERE"
    return
  fi
  local name canary rows
  name="kx-e2e-import-${RUN//./-}"
  canary="kxcanary-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
  import_file "$name" "$canary" >"$HERE/k8s.yaml"

  kx_ci import-dry-run import k8s.yaml --dry-run
  if contains "$OUT$ERR" "$canary"; then
    fail import-dry-run "kx import --dry-run printed a value from the file"
  elif [ "$RC" -eq 4 ]; then
    fail import-dry-run "kx import --dry-run exited 4: $(first_line "$ERR") Kubernetix must import files for ${ORG:-the organization} (YAML_IMPORT, and the organization on YAML_IMPORT_ORGS)"
    return
  elif [ "$RC" -ne 0 ] || ! contains "$OUT" "WHAT WE CREATE" || ! contains "$OUT" "app $name"; then
    fail import-dry-run "kx import --dry-run exited $RC; want 0 and a table that creates app $name: $(first_line "$ERR")"
  elif ! contains "$ERR" "We keep a copy of this file"; then
    fail import-dry-run "kx import --dry-run didn't say that Kubernetix keeps a copy of the file"
  else
    rows="$(printf '%s\n' "$OUT" | sed -n '2,$p' | grep -c .)"
    pass import-dry-run "kx import --dry-run showed $rows rows for app $name, without a value from the file"
  fi

  kx_ci import-json import k8s.yaml --dry-run --json
  if contains "$OUT$ERR" "$canary"; then
    fail import-json "kx import --dry-run --json printed a value from the file"
  elif [ "$RC" -ne 0 ] || ! jq -e --arg n "$name" '(.import_id | type) == "string" and (.file.bytes > 0) and
      any(.apps[]; .name == $n and .chosen) and (.rows | length) > 0 and (.rows | all(has("label") and has("code") and has("line"))) and
      any(.inputs_needed[]; .key == "secret.DB_URL") and (.offer | type) == "object" and .created == null and .dry_run == true' <<<"$OUT" >/dev/null 2>&1; then
    fail import-json "kx import --dry-run --json exited $RC; want import_id, file, apps (with $name chosen), rows, inputs_needed (secret.DB_URL), offer, created null and dry_run true"
  else
    pass import-json "kx import --dry-run --json has import_id, file, apps, rows, inputs_needed, offer, created and dry_run"
  fi

  kx_ci import-input import k8s.yaml --json
  if contains "$OUT$ERR" "$canary"; then
    fail import-input "kx import in CI printed a value from the file"
  elif [ "$RC" -ne 2 ] || [ "$(json .error.code)" != import_input_needed ]; then
    fail import-input "kx import in CI with an input missing exited $RC ($(json '.error.code // "no code"')); want 2 and import_input_needed"
  else
    pass import-input "kx import in CI exits 2 (import_input_needed) for the input it needs, without a value from the file"
  fi

  kx_ci import-yes import k8s.yaml --yes --json
  if contains "$OUT$ERR" "$canary"; then
    fail import-yes "kx import --yes printed a value from the file"
  elif [ "$RC" -ne 3 ] || [ "$(json .error.code)" != token_not_allowed ]; then
    fail import-yes "kx import --yes with a token for one app exited $RC ($(json '.error.code // "no code"')); want 3 and token_not_allowed, before creating anything"
  else
    pass import-yes "kx import --yes exits 3 (token_not_allowed): a token for one app can't create apps"
  fi
}

finish() {
  local deploys="deploys: $DEPLOYS this run${LEFT_TODAY:+, $LEFT_TODAY left today in ${ORG:-the organization}}"
  printf '\ne2e: %d passed, %d failed, %d skipped; %s\n' "$PASSED" "$FAILED" "$SKIPPED" "$deploys"
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    {
      printf '### kx e2e: %s\n\n' "$1"
      printf '%d passed, %d failed, %d skipped; %s.\n\n| Result | Check | What happened |\n|---|---|---|\n' "$PASSED" "$FAILED" "$SKIPPED" "$deploys"
      printf '%s\n' "${ROWS[@]}"
    } >>"$GITHUB_STEP_SUMMARY"
  fi
  [ "$FAILED" -eq 0 ]
}

run() {
  setup "$@"
  echo "kx e2e run $RUN: $KX against $APP"
  if check_version; then
    check_token
    check_mistyped_command
    check_secret
    check_quota
    check_no_dockerfile_in_ci
    check_import
    check_generate
    check_deploy_image
    check_deploy
    check_env
    check_scale
    check_rollback
    check_status
    check_logs
  fi
  finish "run $RUN against $APP"
}

# cleanup: whatever the run got to, leave the app live, with one replica and
# without the e2e variable.
cleanup() {
  setup "$@"
  echo "kx e2e cleanup: $APP"
  local changed=""
  if [ "$HAS_ENV" = yes ]; then
    kx_ci cleanup-env env list --app "$APP" --json
    if [ "$RC" -ne 0 ]; then
      fail cleanup-env "kx env list exited $RC: $(first_line "$ERR")"
    elif [ "$(jq -r --arg n "$E2E_VAR" 'any(.names[]; . == $n)' <<<"$OUT" 2>/dev/null)" = true ]; then
      deployed
      kx_ci cleanup-unset env unset "$E2E_VAR" --app "$APP" --timeout "$TIMEOUT"
      if [ "$RC" -eq 0 ]; then changed+="removed $E2E_VAR; "; else fail cleanup-env "kx env unset $E2E_VAR exited $RC: $(first_line "$ERR")"; fi
    fi
  fi
  if [ "$HAS_SCALE" = yes ]; then
    local n
    replicas
    n="$REPLICAS"
    if [ "$RC" -ne 0 ]; then
      fail cleanup-scale "kx status exited $RC: $(first_line "$ERR")"
    elif [ -n "$n" ] && [ "$n" != 1 ]; then
      deployed
      kx_ci cleanup-scale scale 1 --app "$APP" --timeout "$TIMEOUT"
      if [ "$RC" -eq 0 ]; then changed+="scaled from $n to 1; "; else fail cleanup-scale "kx scale 1 exited $RC: $(first_line "$ERR")"; fi
    fi
  fi
  kx_ci cleanup-status status --app "$APP" --json
  local live
  live="$(json '.live_version // 0')"
  if [ "$(json '.deploys_today.limit // 0')" -gt 0 ] 2>/dev/null; then
    LEFT_TODAY="$(($(json .deploys_today.limit) - $(json .deploys_today.used))) of $(json .deploys_today.limit)"
  fi
  if [ "$RC" -eq 0 ] && [ "$live" -gt 0 ] 2>/dev/null; then
    pass cleanup "$APP is live at v$live ($(json '.url // "no URL"')), ${changed:-nothing needed changing}"
  else
    fail cleanup "kx status exited $RC and shows no live version of $APP; deploy it from the dashboard"
  fi
  finish "cleanup of $APP"
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  case "${1:-}" in
    run) shift && run "$@" ;;
    cleanup) shift && cleanup "$@" ;;
    *) usage ;;
  esac
fi
