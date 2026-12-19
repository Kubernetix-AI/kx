#!/usr/bin/env bash
# e2e_mcp_test.sh: run kx mcp against the real Kubernetix as an AI agent would.
#
# Usage: scripts/e2e_mcp_test.sh run <kx>   read the e2e app with every read tool and deploy it once
#
# Environment (as for scripts/e2e.sh):
#   KX_TOKEN            an API token limited to the e2e app, with Deploy and
#                       Read (never printed)
#   KX_E2E_APP          the app to deploy, which must already exist
#   KX_ORG              the token's organization (kx reads it too)
#   KX_E2E_WORK         a folder for the run's files (default: a new temporary one)
#   KX_E2E_TIMEOUT      how long the deploy may take to go live (default: 8m)
#   KX_E2E_BASE_IMAGE   the image deployed, as scripts/e2e.sh deploys it with
#                       --image (its page says "Welcome to nginx")
#   KX_E2E_CREATE_APP   opt-in: the name of a NEW app for create_app to make
#                       (default: unset, and create_app isn't called)
#   KX_E2E_CREATE_TOKEN the token create_app uses: one for all apps, with
#                       Deploy (default: KX_TOKEN, which, limited to the e2e
#                       app, can't create apps; never printed)
#
# kx mcp speaks JSON-RPC on standard input and output. Each check starts
# kx mcp without a terminal (CI=true, GITHUB_ACTIONS unset), sends initialize
# (2025-11-25), notifications/initialized and the check's requests, one per
# line, and reads the answers when kx mcp ends at the end of its input.
# kx mcp reads the login again for each tool call, so one session per check
# is what an agent sees too.
#
# The checks: initialize, tools/list (the nine tools, the five read tools
# marked read-only, none that deletes), list_apps finding the app, get_app
# (no variable's value shown), app_status, get_logs, usage, arguments that
# don't fit a tool (an isError result, not a JSON-RPC error), one deploy of
# KX_E2E_BASE_IMAGE, app_status until that deployment is live, the app's URL
# serving its page, and no session printing the token. Every check prints
# one line, "PASS name: what happened", "FAIL name: ..." or "SKIP name: why",
# as scripts/e2e.sh does. A kx older than 1.4 has no kx mcp, and the run is
# skipped; a kx 1.4 or newer without it fails. The run exits 1 when any
# check failed.
#
# The run deploys once and leaves the app live with KX_E2E_BASE_IMAGE, as
# scripts/e2e.sh's own --image deploy does. It isn't part of the e2e gate:
# no workflow runs it.
#
# create_app makes an app that only a person can delete (kx mcp deletes
# nothing), so the run calls it only when KX_E2E_CREATE_APP names a new app:
# then create_app makes it from KX_E2E_BASE_IMAGE (a second deploy) and
# app_status waits for it to go live. The run leaves that app in place and
# says so; deleting it, in the dashboard, is left to a person. Without
# KX_E2E_CREATE_APP the create-app check is skipped.
set -uo pipefail

FEATURES_SINCE=1.4
PROTOCOL=2025-11-25
READ_TOOLS="app_status get_app get_logs list_apps usage"
ALL_TOOLS="app_status create_app deploy get_app get_logs list_apps rollback set_env usage"
INITIALIZED='{"jsonrpc":"2.0","method":"notifications/initialized"}'

PASSED=0
FAILED=0
SKIPPED=0
DEPLOYS=0
LIMIT=0
LEFT=0
BROKEN=""
LEAKED=""
ROWS=()

usage() {
  sed -n '2,4p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//' >&2
  exit 2
}

die() {
  echo "e2e mcp: $*" >&2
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
  printf '::%s title=e2e mcp %s::%s\n' "$1" "$2" "$(escape "$3")"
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

# fail_needed STEP MESSAGE: a check that later checks need failed, so they
# are skipped.
fail_needed() {
  fail "$1" "$2"
  BROKEN="${BROKEN:-$1}"
}

# can_run STEP: whether STEP may run (no check it needs failed).
can_run() {
  [ -z "$BROKEN" ] && return 0
  SKIPPED=$((SKIPPED + 1))
  printf 'SKIP %s: not run, because %s failed\n' "$1" "$BROKEN"
  row SKIP "$1" "not run, because $BROKEN failed"
  return 1
}

contains() { case "$1" in *"$2"*) return 0 ;; esac; return 1; }

# version_at_least VERSION MAJOR.MINOR: whether VERSION's major.minor is at
# least MAJOR.MINOR (1.4.0-rc.1 counts as 1.4; "dev" as nothing).
version_at_least() {
  local v="${1#v}" want_major="${2%%.*}" want_minor="${2#*.}"
  [[ "$v" =~ ^([0-9]+)\.([0-9]+)\. ]] || return 1
  local major="${BASH_REMATCH[1]}" minor="${BASH_REMATCH[2]}"
  [ "$major" -gt "$want_major" ] || { [ "$major" -eq "$want_major" ] && [ "$minor" -ge "$want_minor" ]; }
}

# seconds_of DURATION: DURATION (90, 90s, 8m or 1h) in seconds.
seconds_of() {
  [[ "$1" =~ ^([0-9]+)([smh]?)$ ]] || return 1
  case "${BASH_REMATCH[2]}" in
    m) echo $((BASH_REMATCH[1] * 60)) ;;
    h) echo $((BASH_REMATCH[1] * 3600)) ;;
    *) echo "${BASH_REMATCH[1]}" ;;
  esac
}

# show STEP: print what kx mcp answered for STEP, indented (and folded on
# GitHub), with the tokens masked.
show() {
  local f line
  [ "${GITHUB_ACTIONS:-}" = true ] && printf '::group::kx mcp output: %s\n' "$1"
  for f in "$LOGS/$1.err" "$LOGS/$1.out"; do
    [ -s "$f" ] || continue
    while IFS= read -r line || [ -n "$line" ]; do
      line="${line//"$KX_TOKEN"/***}"
      printf '    %s\n' "${line//"$CREATE_TOKEN"/***}"
    done <"$f"
  done
  [ "${GITHUB_ACTIONS:-}" = true ] && echo '::endgroup::'
  return 0
}

# kx_ci ARG...: run the kx under test as "any other CI" would, without a
# terminal. Sets RC and OUT (standard output).
kx_ci() {
  OUT="$(cd "$WORK" && exec env -u GITHUB_ACTIONS -u GITLAB_CI -u BITBUCKET_BUILD_NUMBER CI=true \
    KX_CONFIG_DIR="$WORK/config" timeout 2m "$KX" "$@" </dev/null 2>/dev/null)"
  RC=$?
}

has_mcp() { "$KX" mcp --help 2>/dev/null | grep -q "^  kx mcp\( \|$\)"; }

# mcp STEP REQUEST...: one kx mcp session, as an agent starts it: initialize,
# notifications/initialized, then each REQUEST, with KX_TOKEN (or, with
# AS=create, KX_E2E_CREATE_TOKEN). Sets RC, OUT (the answers) and ERR, and
# notes a session that printed either token.
mcp() {
  local step="$1" token="$KX_TOKEN"
  shift
  [ "${AS:-}" = create ] && token="$CREATE_TOKEN"
  printf '%s\n' "$INIT" "$INITIALIZED" "$@" >"$LOGS/$step.in"
  (cd "$WORK" && exec env -u GITHUB_ACTIONS -u GITLAB_CI -u BITBUCKET_BUILD_NUMBER CI=true \
    KX_TOKEN="$token" KX_CONFIG_DIR="$WORK/config" timeout 5m "$KX" mcp) <"$LOGS/$step.in" >"$LOGS/$step.out" 2>"$LOGS/$step.err"
  RC=$?
  OUT="$(cat "$LOGS/$step.out")"
  ERR="$(cat "$LOGS/$step.err")"
  if contains "$OUT$ERR" "$KX_TOKEN" || contains "$OUT$ERR" "$CREATE_TOKEN"; then LEAKED="${LEAKED:+$LEAKED, }$step"; fi
  [ "${QUIET:-}" = yes ] || show "$step"
}

# request ID METHOD: a JSON-RPC request without params.
request() { printf '{"jsonrpc":"2.0","id":%s,"method":"%s"}' "$1" "$2"; }

# call ID TOOL ARGUMENTS: a tools/call request.
call() { printf '{"jsonrpc":"2.0","id":%s,"method":"tools/call","params":{"name":"%s","arguments":%s}}' "$1" "$2" "$3"; }

# answer ID: kx mcp's answer to request ID, or nothing.
answer() { jq -cR --argjson id "$1" 'fromjson? | select(type == "object" and .id == $id)' <<<"$OUT" 2>/dev/null | head -n 1; }

# result ID: read tool call ID's answer. Sets IS_ERROR (true, false, or
# rpc-error for a JSON-RPC error, none for no answer) and RESULT, the JSON
# in its text content.
result() {
  local a
  a="$(answer "$1")"
  RESULT=""
  if [ -z "$a" ]; then
    IS_ERROR=none
    return
  fi
  IS_ERROR="$(jq -r 'if .result then (.result.isError | tostring) else "rpc-error" end' <<<"$a" 2>/dev/null)" || IS_ERROR=none
  RESULT="$(jq -c '.result.content[0].text // empty | fromjson?' <<<"$a" 2>/dev/null)" || RESULT=""
}

r() { jq -r "$1" <<<"$RESULT" 2>/dev/null; }

# why: what went wrong with the last tool call, in one line.
why() {
  case "$IS_ERROR" in
    none) echo "kx mcp exited $RC without answering" ;;
    rpc-error) echo "a JSON-RPC error: $(answer "$ID" | jq -r '.error.message' 2>/dev/null)" ;;
    *) echo "$(r '.error // "an error"'): $(r '.message // ""')" ;;
  esac
}

# tool STEP TOOL ARGUMENTS: one session calling TOOL. Sets ID, IS_ERROR
# and RESULT.
tool() {
  ID=1
  mcp "$1" "$(call "$ID" "$2" "$3")"
  result "$ID"
}

# fetch URL: GET URL; sets CODE and BODY.
fetch() {
  local f="$WORK/body"
  : >"$f"
  CODE="$(curl -sS --max-time 20 -o "$f" -w '%{http_code}' "$1" 2>/dev/null)" || CODE=000
  BODY="$(cat "$f")"
}

# serves URL TEXT: wait until URL answers 200 with TEXT in its page.
serves() {
  local i
  for ((i = 1; i <= POLL_TRIES; i++)); do
    fetch "$1"
    [ "$CODE" = 200 ] && contains "$BODY" "$2" && return 0
    [ "$i" -lt "$POLL_TRIES" ] && sleep "$POLL_SECONDS"
  done
  return 1
}

setup() {
  KX="${1:-}"
  [ -n "$KX" ] || usage
  [ -x "$KX" ] || die "$KX isn't a kx this script can run."
  KX="$(cd "$(dirname "$KX")" && pwd -P)/$(basename "$KX")"
  [ -n "${KX_TOKEN:-}" ] || die "KX_TOKEN is empty. Set it to the e2e token (the KX_E2E_TOKEN secret)."
  APP="${KX_E2E_APP:-}"
  [ -n "$APP" ] || die "KX_E2E_APP is empty. Set it to the e2e app's name."
  WORK="${KX_E2E_WORK:-$(mktemp -d)}"
  mkdir -p "$WORK/logs" "$WORK/config" || die "can't create $WORK"
  WORK="$(cd "$WORK" && pwd -P)"
  LOGS="$WORK/logs"
  TIMEOUT="${KX_E2E_TIMEOUT:-8m}"
  TIMEOUT_SECONDS="$(seconds_of "$TIMEOUT")" || die "KX_E2E_TIMEOUT must be a length of time like 90s, 8m or 1h."
  BASE_IMAGE="${KX_E2E_BASE_IMAGE:-nginx/nginx-unprivileged:1.30-alpine}"
  BASE_PAGE="Welcome to nginx"
  POLL_TRIES="${KX_E2E_POLL_TRIES:-18}"
  POLL_SECONDS="${KX_E2E_POLL_SECONDS:-5}"
  ORG="${KX_ORG:-}"
  NEW_APP="${KX_E2E_CREATE_APP:-}"
  CREATE_TOKEN="${KX_E2E_CREATE_TOKEN:-$KX_TOKEN}"
  if [ -n "$NEW_APP" ] && [ "$NEW_APP" = "$APP" ]; then
    die "KX_E2E_CREATE_APP must name a new app, not $APP."
  fi
  NEEDED=1
  [ -n "$NEW_APP" ] && NEEDED=2
  KX_VERSION=unknown
  APP_ID=""
  APP_URL=""
  DEPLOYMENT=""
  INIT='{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"'"$PROTOCOL"'","capabilities":{},"clientInfo":{"name":"kx-e2e-mcp","version":"1"}}}'
}

check_version() {
  kx_ci version --json
  KX_VERSION="$(jq -r '.version // empty' <<<"$OUT" 2>/dev/null)"
  if [ "$RC" -ne 0 ] || [ -z "$KX_VERSION" ]; then
    fail version "kx version --json exited $RC without a version"
    return 1
  fi
  if has_mcp; then
    pass version "kx $KX_VERSION has kx mcp"
  elif version_at_least "$KX_VERSION" "$FEATURES_SINCE"; then
    fail mcp "kx $KX_VERSION has no kx mcp, which kx $FEATURES_SINCE added"
    return 1
  else
    skip mcp "kx $KX_VERSION has no kx mcp (kx $FEATURES_SINCE added it), so the run is skipped"
    return 1
  fi
}

check_tools() {
  mcp tools "$(request 1 tools/list)"
  local init got want writable
  init="$(answer 0)"
  if [ "$(jq -r '.result.protocolVersion' <<<"$init" 2>/dev/null)" != "$PROTOCOL" ] ||
    [ "$(jq -r '.result.serverInfo.name' <<<"$init" 2>/dev/null)" != kubernetix ] ||
    [ "$(jq -r '.result.capabilities.tools | type' <<<"$init" 2>/dev/null)" != object ]; then
    fail_needed initialize "kx mcp exited $RC; initialize with $PROTOCOL should answer $PROTOCOL, server kubernetix and the tools capability"
    return
  fi
  pass initialize "kx mcp answers initialize with $PROTOCOL as $(jq -r '.result.serverInfo.name + " " + .result.serverInfo.version' <<<"$init")"

  local list
  list="$(answer 1)"
  got="$(jq -r '[.result.tools[].name] | sort | join(" ")' <<<"$list" 2>/dev/null)"
  want="$ALL_TOOLS"
  if [ "$got" != "$want" ]; then
    fail_needed tools-list "tools/list gave \"$got\"; want \"$want\""
    return
  fi
  writable="$(jq -r --arg read "$READ_TOOLS" '
    ($read | split(" ")) as $r
    | [.result.tools[] | select((.annotations.readOnlyHint == true) != (.name | IN($r[]))) | .name] | join(", ")' <<<"$list" 2>/dev/null)"
  if [ -n "$writable" ]; then
    fail tools-list "readOnlyHint is wrong for: $writable (the read tools are $READ_TOOLS)"
    return
  fi
  pass tools-list "tools/list has the nine tools, none that deletes; readOnlyHint only on $READ_TOOLS"
}

check_list_apps() {
  can_run list-apps || return
  tool list-apps list_apps '{}'
  if [ "$IS_ERROR" != false ]; then
    fail_needed list-apps "list_apps failed: $(why)"
    return
  fi
  APP_ID="$(jq -r --arg app "$APP" '.apps[]? | select(.name == $app) | .id' <<<"$RESULT" 2>/dev/null | head -n 1)"
  if [ -z "$APP_ID" ]; then
    fail_needed list-apps "list_apps gave $(r '.count // 0') app(s), none called $APP"
    return
  fi
  pass list-apps "list_apps finds $APP ($APP_ID) among $(r '.count') app(s)$(r 'if .note then ": " + .note else "" end')"
}

# check_reads: get_app, app_status, get_logs and usage in one session, and
# arguments that don't fit a tool.
check_reads() {
  can_run reads || return
  local args='{"app_id":"'"$APP_ID"'"}'
  mcp reads "$(call 1 get_app "$args")" "$(call 2 app_status "$args")" \
    "$(call 3 get_logs '{"app_id":"'"$APP_ID"'","limit":20,"since":"1h"}')" \
    "$(call 4 usage '{}')" "$(call 5 get_app '{}')"

  ID=1 && result 1
  local shown
  shown="$(r '[(.env_vars // {}) | to_entries[] | select(.value != "") | .key] | join(", ")')"
  if [ "$IS_ERROR" != false ] || [ "$(r .id)" != "$APP_ID" ]; then
    fail get-app "get_app failed: $(why)"
  elif [ -n "$shown" ]; then
    fail get-app "get_app showed the value of $shown; values must be hidden"
  else
    APP_URL="$(r '.url // empty')"
    pass get-app "get_app shows $APP at ${APP_URL:-no URL}, status $(r '.status // "unknown"'), $(r '(.env_vars // {}) | length') variable(s) with values hidden"
  fi

  ID=2 && result 2
  if [ "$IS_ERROR" != false ] || [ "$(r .app.id)" != "$APP_ID" ]; then
    fail app-status "app_status failed: $(why)"
  elif [ -n "$(r '.warnings // empty')" ]; then
    fail app-status "app_status couldn't read everything: $(r '[.warnings[] | .call + " (" + .error + ")"] | join(", ")')"
  else
    pass app-status "app_status shows $(r '(.deployments // []) | length') recent deployment(s) (newest: $(r '(.deployments // [])[0] | if . then "v\(.version) \(.status)" else "none" end')) and $(r '(.replicas // []) | length') replica(s)"
  fi

  ID=3 && result 3
  if [ "$IS_ERROR" != false ] || [ "$(r .app_id)" != "$APP_ID" ] || [ "$(r '.lines | type')" != array ]; then
    fail get-logs "get_logs failed: $(why)"
  else
    pass get-logs "get_logs gives $(r .count) line(s) from the last hour (limit 20)"
  fi

  ID=4 && result 4
  local used limit
  if [ "$IS_ERROR" != false ] || [ -z "$(r '.plan // empty')" ]; then
    fail_needed usage "usage failed: $(why)"
  else
    used="$(r '.usage.deployments_today.current // 0')"
    limit="$(r '.usage.deployments_today.limit // 0')"
    if [ "$limit" -gt 0 ] 2>/dev/null; then
      LIMIT="$limit"
      LEFT=$((limit - used))
      if [ "$LEFT" -lt "$NEEDED" ]; then
        fail_needed usage "$LEFT deploys are left today in ${ORG:-the organization} ($used of $limit started); this run needs $NEEDED"
      else
        pass usage "usage shows plan $(r .plan), $LEFT of $limit deploys left today"
      fi
    else
      pass usage "usage shows plan $(r .plan), with no daily deploy limit"
    fi
  fi

  ID=5 && result 5
  if [ "$IS_ERROR" = true ] && [ "$(r .error)" = invalid_arguments ]; then
    pass invalid-arguments "get_app without app_id is an isError result the agent can read: $(r .message)"
  else
    fail invalid-arguments "get_app without app_id should be an isError result with error invalid_arguments; got $(why)"
  fi
}

check_deploy() {
  can_run deploy || return
  DEPLOYS=$((DEPLOYS + 1))
  tool deploy deploy '{"app_id":"'"$APP_ID"'","image_url":"'"$BASE_IMAGE"'"}'
  DEPLOYMENT="$(r '.id // empty')"
  if [ "$IS_ERROR" != false ] || [ -z "$DEPLOYMENT" ] || ! [ "$(r '.version // 0')" -gt 0 ] 2>/dev/null; then
    fail_needed deploy "deploy of $BASE_IMAGE failed: $(why)"
    return
  fi
  pass deploy "deploy of $BASE_IMAGE started v$(r .version) ($DEPLOYMENT), status $(r .status)"
}

# wait_live STEP APP_ID DEPLOYMENT: app_status until DEPLOYMENT is ready
# or failed, or KX_E2E_TIMEOUT has passed. Prints STEP's result; fails
# (returns 1) unless it went live.
wait_live() {
  local step="$1" app_id="$2" deployment="$3" start now status="not seen" n=0 dep
  start="$(date +%s)"
  while :; do
    n=$((n + 1))
    QUIET=yes tool "$step-$n" app_status '{"app_id":"'"$app_id"'"}'
    if [ "$IS_ERROR" = false ]; then
      dep="$(jq -c --arg id "$deployment" '(.deployments // [])[] | select(.id == $id)' <<<"$RESULT" 2>/dev/null)"
      [ -n "$dep" ] && status="$(jq -r .status <<<"$dep")"
      case "$status" in
        ready)
          show "$step-$n"
          pass "$step" "app_status shows $deployment ready after $(($(date +%s) - start)) s ($n look(s))"
          return 0
          ;;
        failed)
          show "$step-$n"
          fail_needed "$step" "app_status shows $deployment failed: $(jq -r '[.error_code, .error_message_customer] | map(select(. != null and . != "")) | join(": ")' <<<"$dep")"
          return 1
          ;;
      esac
    fi
    now="$(date +%s)"
    if [ $((now - start)) -ge "$TIMEOUT_SECONDS" ]; then
      show "$step-$n"
      local last=answered
      [ "$IS_ERROR" = false ] || last="$(why)"
      fail_needed "$step" "$deployment was still $status after $TIMEOUT (last app_status: $last)"
      return 1
    fi
    sleep "$POLL_SECONDS"
  done
}

# check_live: the deployment goes live, then the app's URL serves the
# image's page.
check_live() {
  can_run deploy-live || return
  wait_live deploy-live "$APP_ID" "$DEPLOYMENT" || return

  if [ -z "$APP_URL" ]; then
    fail deploy-url "get_app gave no URL for $APP"
  elif serves "$APP_URL" "$BASE_PAGE"; then
    pass deploy-url "$APP_URL answers 200 with the page of $BASE_IMAGE"
  else
    fail deploy-url "$APP_URL answered $CODE without the page of $BASE_IMAGE (\"$BASE_PAGE\")"
  fi
}

# check_create: only with KX_E2E_CREATE_APP. create_app makes that app
# from the base image and starts its first deploy, which goes live. The app
# stays: a person deletes it.
check_create() {
  can_run create-app || return
  if [ -z "$NEW_APP" ]; then
    skip create-app "not run: create_app makes a new app that only a person can delete. Set KX_E2E_CREATE_APP to a new app's name (and KX_E2E_CREATE_TOKEN to a token for all apps with Deploy) to run it"
    return
  fi
  DEPLOYS=$((DEPLOYS + 1))
  ID=1
  AS=create mcp create-app "$(call "$ID" create_app '{"name":"'"$NEW_APP"'","image_url":"'"$BASE_IMAGE"'"}')"
  result "$ID"
  local new_id deployment
  new_id="$(r '.app.id // .app_id // empty')"
  deployment="$(r '.deployment.id // empty')"
  if [ "$IS_ERROR" != false ] || [ "$(r .app.name)" != "$NEW_APP" ] || [ -z "$new_id" ] || [ -z "$deployment" ]; then
    fail_needed create-app "create_app $NEW_APP failed: $(why)"
    if [ "$(r '.app_created // false')" = true ]; then
      warn create-app "$NEW_APP was created (app id $(r .app_id)) though its first deploy didn't start; a person must delete it in the dashboard"
    fi
    return
  fi
  pass create-app "create_app made $NEW_APP ($new_id) and started its first deploy ($deployment), status $(r .deployment.status)"
  warn create-app "$NEW_APP ($new_id) is left in ${ORG:-the organization}: kx mcp can't delete apps, so a person must delete it in the dashboard"
  AS=create wait_live create-app-live "$new_id" "$deployment" || return
}

check_secrets() {
  if [ -n "$LEAKED" ]; then
    fail secrets "kx mcp printed a token in: $LEAKED"
  else
    pass secrets "no kx mcp session printed a token, on standard output or standard error"
  fi
}

finish() {
  local deploys="deploys: $DEPLOYS this run"
  [ "$LIMIT" -gt 0 ] && deploys+=", $((LEFT - DEPLOYS)) of $LIMIT left today in ${ORG:-the organization}"
  printf '\ne2e mcp: %d passed, %d failed, %d skipped; %s\n' "$PASSED" "$FAILED" "$SKIPPED" "$deploys"
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
    {
      printf '### kx mcp e2e: %s\n\n' "$1"
      printf '%d passed, %d failed, %d skipped; %s.\n\n| Result | Check | What happened |\n|---|---|---|\n' "$PASSED" "$FAILED" "$SKIPPED" "$deploys"
      printf '%s\n' "${ROWS[@]}"
    } >>"$GITHUB_STEP_SUMMARY"
  fi
  [ "$FAILED" -eq 0 ]
}

run() {
  setup "$@"
  echo "kx mcp e2e: $KX against $APP"
  if check_version; then
    check_tools
    check_list_apps
    check_reads
    check_deploy
    check_live
    check_create
    check_secrets
  fi
  finish "$APP"
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  case "${1:-}" in
    run) shift && run "$@" ;;
    *) usage ;;
  esac
fi
