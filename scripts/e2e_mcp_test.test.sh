#!/usr/bin/env bash
# Tests for scripts/e2e_mcp_test.sh. A fake kx (whose kx mcp answers
# JSON-RPC from a small state folder, with bugs to inject) and a fake curl
# stand in for kx and the deployed app, so the tests need only bash, jq and
# coreutils, and no network.
set -euo pipefail

SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)/scripts/e2e_mcp_test.sh"
TMP="$(mktemp -d)"
TMP="$(cd "$TMP" && pwd -P)"
trap '[ -n "${KEEP_TMP:-}" ] || rm -rf "$TMP"' EXIT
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
  if grep -qF -- "$2" "$3"; then ok "$1"; else not_ok "$1" "missing: $2" "in $3:" "$(sed -n '1,200p' "$3")"; fi
}
expect_not_in() { # NAME NEEDLE FILE
  if ! grep -qF -- "$2" "$3"; then ok "$1"; else not_ok "$1" "unexpected: $2" "$(grep -F -- "$2" "$3")"; fi
}

# ---------------------------------------------------------------------------
# The functions on their own.
# shellcheck source=e2e_mcp_test.sh disable=SC1091
source "$SCRIPT"

at_least() { if version_at_least "$1" "$2"; then echo yes; else echo no; fi; }
expect_eq "1.3.0 is at least 1.3" yes "$(at_least 1.3.0 1.3)"
expect_eq "1.3.0-rc.1 is at least 1.3" yes "$(at_least 1.3.0-rc.1 1.3)"
expect_eq "2.0.0 is at least 1.3" yes "$(at_least 2.0.0 1.3)"
expect_eq "1.4.0 is at least 1.3" yes "$(at_least 1.4.0 1.3)"
expect_eq "1.2.0 is not at least 1.3" no "$(at_least 1.2.0 1.3)"
expect_eq "dev is not at least 1.3" no "$(at_least dev 1.3)"

expect_eq "seconds_of takes minutes" 480 "$(seconds_of 8m)"
expect_eq "seconds_of takes hours" 3600 "$(seconds_of 1h)"
expect_eq "seconds_of takes seconds" 90 "$(seconds_of 90s)"
expect_eq "seconds_of takes a bare number" 45 "$(seconds_of 45)"
if seconds_of "8 minutes" >/dev/null 2>&1 || seconds_of 1d >/dev/null 2>&1; then
  not_ok "seconds_of refuses what isn't a length of time"
else
  ok "seconds_of refuses what isn't a length of time"
fi

# shellcheck disable=SC2034 # read by result, from e2e_mcp_test.sh
OUT='{"jsonrpc":"2.0","id":0,"result":{}}
not json
{"jsonrpc":"2.0","id":2,"result":{"isError":true,"content":[{"type":"text","text":"{\"error\":\"invalid_arguments\",\"message\":\"m\"}"}]}}
{"jsonrpc":"2.0","id":3,"error":{"code":-32602,"message":"Invalid params: no"}}'
result 2
expect_eq "result reads isError" true "$IS_ERROR"
expect_eq "result reads the text content's JSON" invalid_arguments "$(r .error)"
result 3
expect_eq "result tells a JSON-RPC error" rpc-error "$IS_ERROR"
result 9
expect_eq "result tells no answer" none "$IS_ERROR"
expect_eq "escape keeps annotations on one line" "a%25b%0Ac%0Dd" "$(escape $'a%b\nc\rd')"

# ---------------------------------------------------------------------------
# The whole run, against a fake kx and a fake app.

FAKEBIN="$TMP/fakebin"
mkdir -p "$FAKEBIN"

# The fake kx keeps the app's deployments in $FAKE_STATE and logs every
# call to $FAKE_LOG. FAKE_VERSION is its version; FAKE_NO_MCP=1 leaves out
# kx mcp. FAKE_BUG injects mistakes.
cat >"$FAKEBIN/kx" <<'EOF'
#!/usr/bin/env bash
set -uo pipefail
S="$FAKE_STATE"
bugs=",${FAKE_BUG:-},"
bug() { case "$bugs" in *",$1,"*) return 0 ;; esac; return 1; }
version="${FAKE_VERSION:-1.3.0}"
which_token() {
  if [ -z "${KX_TOKEN:-}" ]; then echo unset
  elif [ -n "${FAKE_CREATE_TOKEN:-}" ] && [ "$KX_TOKEN" = "$FAKE_CREATE_TOKEN" ]; then echo create
  else echo set; fi
}
printf '%s | GITHUB_ACTIONS=%s CI=%s token=%s tty=%s\n' "$*" "${GITHUB_ACTIONS:-}" "${CI:-}" \
  "$(which_token)" "$([ -t 0 ] && echo yes || echo no)" >>"$FAKE_LOG"

case "$*" in
  "version --json")
    printf '{"version":"%s","commit":"0123456789abcdef"}\n' "$version"
    exit 0 ;;
  "mcp --help")
    if [ -n "${FAKE_NO_MCP:-}" ]; then printf 'Usage:\n  kx [flags]\n'; else printf 'Usage:\n  kx mcp [flags]\n'; fi
    exit 0 ;;
  mcp) [ -z "${FAKE_NO_MCP:-}" ] || { echo "kx has no command called \"mcp\"." >&2; exit 2; } ;;
  *) echo "the fake kx doesn't do: $*" >&2; exit 2 ;;
esac

read_state() { cat "$S/$1" 2>/dev/null || echo "${2:-}"; }
app="$FAKE_APP"
url="https://kx-ci-e2e.example.test"

# send ID RESULT: a JSON-RPC result.
send() { printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$1" "$2"; }
# content ID JSON IS_ERROR: a tools/call result holding JSON.
content() { send "$1" "$(jq -cn --arg t "$2" --argjson e "$3" '{content: [{type: "text", mimeType: "application/json", text: $t}], isError: $e}')"; }

tools() {
  local names="list_apps get_app app_status get_logs usage create_app deploy rollback set_env"
  bug missing-tool && names="${names% set_env}"
  bug delete-tool && names+=" delete_app"
  local n ro list="[]"
  for n in $names; do
    ro=false
    case " list_apps get_app app_status get_logs usage " in *" $n "*) ro=true ;; esac
    bug writable-read && [ "$n" = get_logs ] && ro=false
    list="$(jq -c --arg n "$n" --argjson ro "$ro" '. + [{name: $n, inputSchema: {type: "object"}, annotations: {readOnlyHint: $ro}}]' <<<"$list")"
  done
  printf '{"tools":%s}' "$list"
}

# new_deployments: the created app's first deploy, live on the second look.
new_deployments() {
  local looks
  looks=$(($(read_state newlooks 0) + 1))
  echo "$looks" >"$S/newlooks"
  local st=pending
  [ "$looks" -ge 2 ] && st=ready
  bug new-app-fails && st=failed
  printf '[{"id":"dep-n1","version":1,"status":"%s"}]' "$st"
}

deployments() {
  # Each look moves the newest deployment on: pending, then ready (or
  # failed, or never).
  local looks
  looks=$(($(read_state looks 0) + 1))
  echo "$looks" >"$S/looks"
  if [ -f "$S/dep" ]; then
    local st=deploying
    if [ "$looks" -ge "${FAKE_READY_AFTER:-2}" ] && ! bug never-ready; then
      if bug deploy-fails; then st=failed; else st=ready; echo yes >"$S/live"; fi
    fi
    printf '[{"id":"dep-9","version":9,"status":"%s","image_url":"%s"%s},{"id":"dep-8","version":8,"status":"ready"}]' \
      "$st" "$(cat "$S/dep")" "$([ "$st" = failed ] && echo ',"error_code":"crash_loop","error_message_customer":"The app exited at start."')"
  else
    printf '[{"id":"dep-8","version":8,"status":"ready"}]'
  fi
}

app_json() {
  local env='{"LOG_LEVEL":""}'
  bug show-env && env='{"LOG_LEVEL":"debug"}'
  printf '{"id":"app-1","name":"%s","status":"ready","url":"%s","image_url":"nginx","env_vars":%s,"env_vars_hidden":true}' "$app" "$url" "$env"
}

while IFS= read -r line; do
  id="$(jq -r '.id // empty' <<<"$line")"
  method="$(jq -r '.method' <<<"$line")"
  [ -n "$id" ] || continue
  case "$method" in
    initialize)
      pv="$(jq -r '.params.protocolVersion' <<<"$line")"
      bug old-version && pv=2025-06-18
      send "$id" "{\"protocolVersion\":\"$pv\",\"capabilities\":{\"tools\":{}},\"serverInfo\":{\"name\":\"kubernetix\",\"version\":\"$version\"}}" ;;
    tools/list) send "$id" "$(tools)" ;;
    tools/call)
      name="$(jq -r '.params.name' <<<"$line")"
      app_id="$(jq -r '.params.arguments.app_id // empty' <<<"$line")"
      echo "call $name" >>"$FAKE_LOG"
      case "$name" in
        list_apps)
          if bug no-app; then
            content "$id" '{"apps":[{"id":"app-2","name":"other"}],"count":1}' false
          else
            content "$id" "{\"apps\":[$(app_json)],\"count\":1,\"note\":\"This token is for one app, so only that app is listed.\"}" false
          fi ;;
        get_app)
          if [ -z "$app_id" ]; then
            if bug invalid-as-rpc; then
              printf '{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"Invalid params: get_app needs app_id (a string)."}}\n' "$id"
            else
              content "$id" '{"error":"invalid_arguments","message":"get_app needs app_id (a string).","fix":"Call get_app again."}' true
            fi
          elif bug leak-token; then
            content "$id" "{\"id\":\"app-1\",\"name\":\"$app\",\"note\":\"token $KX_TOKEN\"}" false
          else
            content "$id" "$(app_json)" false
          fi ;;
        app_status)
          if [ "$app_id" = app-new ]; then
            content "$id" "{\"app\":{\"id\":\"app-new\",\"name\":\"$(cat "$S/created")\"},\"deployments\":$(new_deployments)}" false
            continue
          fi
          warn=""
          bug status-warning && warn=',"warnings":[{"call":"list_replicas","error":"token_not_allowed","message":"no"}]'
          content "$id" "{\"app\":$(app_json),\"deployments\":$(deployments),\"replicas\":[{\"name\":\"pod-a\",\"ready\":true}]$warn}" false ;;
        get_logs) content "$id" "{\"app_id\":\"$app_id\",\"since\":\"1h\",\"limit\":20,\"count\":1,\"lines\":[{\"time\":\"2026-12-19T10:00:00Z\",\"line\":\"GET / 200\"}]}" false ;;
        usage) content "$id" "{\"org_id\":\"org-1\",\"plan\":\"hobby\",\"usage\":{\"deployments_today\":{\"current\":$(read_state used 0),\"limit\":${FAKE_LIMIT:-100}}}}" false ;;
        create_app)
          new="$(jq -r '.params.arguments.name' <<<"$line")"
          if [ "$(which_token)" != create ] || bug create-refused; then
            content "$id" '{"error":"token_app_mismatch","message":"This token can'"'"'t create apps: creating one needs a token for every app in the organization, with the deploy permission.","fix":"Use your kx login.","status":403}' true
          elif bug create-no-deploy; then
            echo "$new" >"$S/created"
            content "$id" '{"error":"deploy_limit_reached","message":"Kubernetix created the app (app_id app-new), but its first deploy didn'"'"'t start.","app_created":true,"app_id":"app-new","deployed":false}' true
          else
            echo "$new" >"$S/created"
            echo $(($(read_state used 0) + 1)) >"$S/used"
            leak=""
            bug leak-create-token && leak=",\"note\":\"token $KX_TOKEN\""
            content "$id" "{\"app\":{\"id\":\"app-new\",\"name\":\"$new\",\"url\":\"https://$new.example.test\"},\"deployment\":{\"id\":\"dep-n1\",\"version\":1,\"status\":\"pending\"}$leak}" false
          fi ;;
        deploy)
          if bug deploy-refused; then
            content "$id" '{"error":"token_not_allowed","message":"This token doesn'"'"'t have the Deploy permission.","fix":"Use a token with Deploy.","status":403}' true
          else
            jq -r '.params.arguments.image_url' <<<"$line" >"$S/dep"
            echo $(($(read_state used 0) + 1)) >"$S/used"
            content "$id" "{\"id\":\"dep-9\",\"app_id\":\"$app_id\",\"version\":9,\"status\":\"pending\",\"image_url\":\"$(cat "$S/dep")\"}" false
          fi ;;
        *) printf '{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"Invalid params: no tool"}}\n' "$id" ;;
      esac ;;
    *) printf '{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"Method not found"}}\n' "$id" ;;
  esac
done
EOF

# The fake curl is the deployed app: the image's page once the deployment
# is live, before that (or with FAKE_BUG=stale-site) the old one.
cat >"$FAKEBIN/curl" <<'EOF'
#!/usr/bin/env bash
out="" fmt=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift ;;
    -w) fmt="$2"; shift ;;
    --max-time) shift ;;
  esac
  shift
done
case ",${FAKE_BUG:-}," in *,stale-site,*) rm -f "$FAKE_STATE/live" ;; esac
if [ -f "$FAKE_STATE/live" ]; then page="<h1>Welcome to nginx!</h1>"; else page="<h1>the old site</h1>"; fi
printf '%s\n' "$page" >"$out"
[ -n "$fmt" ] && printf '200'
exit 0
EOF
chmod 0755 "$FAKEBIN/kx" "$FAKEBIN/curl"

FAKE_TOKEN="kx_e2emcp0000000000000000000000000000000000fake"

# e2e NAME [VAR=VALUE...]: run scripts/e2e_mcp_test.sh run against the fake
# kx; its output goes to $TMP/NAME.out, its exit code to $TMP/NAME.rc, the
# fake's calls to $TMP/NAME.calls and its state to $TMP/NAME.state.
e2e() {
  local name="$1"
  shift
  mkdir -p "$TMP/$name.state"
  local rc=0
  env -i PATH="$FAKEBIN:$PATH" HOME="$TMP" \
    KX_TOKEN="$FAKE_TOKEN" KX_E2E_APP=kx-ci-e2e KX_ORG=e2e-gi42 \
    KX_E2E_WORK="$TMP/$name.work" KX_E2E_POLL_SECONDS=0 KX_E2E_POLL_TRIES=2 \
    FAKE_STATE="$TMP/$name.state" FAKE_LOG="$TMP/$name.calls" FAKE_APP=kx-ci-e2e \
    "$@" bash "$SCRIPT" run "$FAKEBIN/kx" >"$TMP/$name.out" 2>&1 || rc=$?
  echo "$rc" >"$TMP/$name.rc"
}
rc_of() { cat "$TMP/$1.rc"; }
state_of() { cat "$TMP/$1.state/$2" 2>/dev/null; }

e2e full GITHUB_STEP_SUMMARY="$TMP/full.summary"
expect_eq "kx 1.3: the run passes" 0 "$(rc_of full)"
for line in \
  "PASS version: kx 1.3.0 has kx mcp" \
  "PASS initialize: kx mcp answers initialize with 2025-11-25 as kubernetix 1.3.0" \
  "PASS tools-list: tools/list has the nine tools, none that deletes; readOnlyHint only on app_status get_app get_logs list_apps usage" \
  "PASS list-apps: list_apps finds kx-ci-e2e (app-1) among 1 app(s): This token is for one app, so only that app is listed." \
  "PASS get-app: get_app shows kx-ci-e2e at https://kx-ci-e2e.example.test, status ready, 1 variable(s) with values hidden" \
  "PASS app-status: app_status shows 1 recent deployment(s) (newest: v8 ready) and 1 replica(s)" \
  "PASS get-logs: get_logs gives 1 line(s) from the last hour (limit 20)" \
  "PASS usage: usage shows plan hobby, 100 of 100 deploys left today" \
  "PASS invalid-arguments: get_app without app_id is an isError result the agent can read: get_app needs app_id (a string)." \
  "PASS deploy: deploy of nginx/nginx-unprivileged:1.30-alpine started v9 (dep-9), status pending" \
  "PASS deploy-live: app_status shows dep-9 ready after" \
  "PASS deploy-url: https://kx-ci-e2e.example.test answers 200 with the page of nginx/nginx-unprivileged:1.30-alpine" \
  "SKIP create-app: not run: create_app makes a new app that only a person can delete. Set KX_E2E_CREATE_APP" \
  "PASS secrets: no kx mcp session printed a token"; do
  expect_in "kx 1.3: ${line%%:*}" "$line" "$TMP/full.out"
done
expect_not_in "kx 1.3: nothing fails" "FAIL " "$TMP/full.out"
expect_eq "kx 1.3: only create-app is skipped" 1 "$(grep -c '^SKIP ' "$TMP/full.out")"
expect_in "kx 1.3: the summary counts the checks and the deploy" "e2e mcp: 13 passed, 0 failed, 1 skipped; deploys: 1 this run, 99 of 100 left today in e2e-gi42" "$TMP/full.out"
expect_not_in "kx 1.3: create_app isn't called without the opt-in" "call create_app" "$TMP/full.calls"
expect_eq "kx 1.3: the platform saw one deploy" 1 "$(state_of full used)"
expect_eq "kx 1.3: the deploy was the base image" nginx/nginx-unprivileged:1.30-alpine "$(state_of full dep)"
expect_not_in "kx 1.3: the token is never printed" "$FAKE_TOKEN" "$TMP/full.out"
expect_in "kx 1.3: kx mcp runs as a CI, without a terminal, with the token" "mcp | GITHUB_ACTIONS= CI=true token=set tty=no" "$TMP/full.calls"
expect_not_in "kx 1.3: rollback is never called" "call rollback" "$TMP/full.calls"
expect_not_in "kx 1.3: set_env is never called" "call set_env" "$TMP/full.calls"
expect_eq "kx 1.3: one deploy call" 1 "$(grep -c '^call deploy$' "$TMP/full.calls")"
expect_in "kx 1.3: the job summary has a table" "| PASS | deploy |" "$TMP/full.summary"

e2e github GITHUB_ACTIONS=true FAKE_BUG=show-env
expect_in "on GitHub, a failure is an annotation" "::error title=e2e mcp get-app::get_app showed the value of LOG_LEVEL" "$TMP/github.out"
expect_in "on GitHub, kx mcp's output is folded" "::group::kx mcp output: reads" "$TMP/github.out"
expect_in "on GitHub, kx mcp still runs as any other CI" "mcp | GITHUB_ACTIONS= CI=true" "$TMP/github.calls"

e2e old FAKE_VERSION=1.2.0 FAKE_NO_MCP=1
expect_eq "kx 1.2: the run passes" 0 "$(rc_of old)"
expect_in "kx 1.2: the run is skipped" "SKIP mcp: kx 1.2.0 has no kx mcp (kx 1.3 added it), so the run is skipped" "$TMP/old.out"
expect_in "kx 1.2: nothing deployed" "deploys: 0 this run" "$TMP/old.out"

e2e missing FAKE_NO_MCP=1
expect_eq "a kx 1.3.0 without kx mcp fails" 1 "$(rc_of missing)"
expect_in "a kx 1.3.0 without kx mcp says so" "FAIL mcp: kx 1.3.0 has no kx mcp, which kx 1.3 added" "$TMP/missing.out"

e2e oldver FAKE_BUG=old-version
expect_in "a different protocol version fails initialize" "FAIL initialize:" "$TMP/oldver.out"
expect_in "after a failed initialize, the rest is skipped" "SKIP deploy: not run, because initialize failed" "$TMP/oldver.out"
expect_in "after a failed initialize, nothing is deployed" "deploys: 0 this run" "$TMP/oldver.out"

e2e lesstools FAKE_BUG=missing-tool
expect_in "a missing tool fails tools-list" 'FAIL tools-list: tools/list gave "app_status create_app deploy get_app get_logs list_apps rollback usage"' "$TMP/lesstools.out"
e2e delete FAKE_BUG=delete-tool
expect_in "a tool that deletes fails tools-list" "FAIL tools-list: tools/list gave \"app_status create_app delete_app deploy" "$TMP/delete.out"
expect_eq "a tool that deletes: nothing deployed" "" "$(state_of delete used)"
e2e writable FAKE_BUG=writable-read
expect_in "a read tool not marked read-only fails" "FAIL tools-list: readOnlyHint is wrong for: get_logs" "$TMP/writable.out"

e2e noapp FAKE_BUG=no-app
expect_eq "an app list without the app fails" 1 "$(rc_of noapp)"
expect_in "an app list without the app says so" "FAIL list-apps: list_apps gave 1 app(s), none called kx-ci-e2e" "$TMP/noapp.out"
expect_in "without the app, the reads are skipped" "SKIP reads: not run, because list-apps failed" "$TMP/noapp.out"
expect_eq "without the app, nothing is deployed" "" "$(state_of noapp used)"

e2e env FAKE_BUG=show-env
expect_in "a variable's value shown fails get-app" "FAIL get-app: get_app showed the value of LOG_LEVEL; values must be hidden" "$TMP/env.out"

e2e leak FAKE_BUG=leak-token
expect_eq "a printed token fails the run" 1 "$(rc_of leak)"
expect_in "a printed token names the session" "FAIL secrets: kx mcp printed a token in: reads" "$TMP/leak.out"
expect_not_in "a printed token is masked in the run's output" "$FAKE_TOKEN" "$TMP/leak.out"

e2e rpc FAKE_BUG=invalid-as-rpc
expect_in "bad arguments as a JSON-RPC error fail" "FAIL invalid-arguments: get_app without app_id should be an isError result with error invalid_arguments; got a JSON-RPC error: Invalid params: get_app needs app_id (a string)." "$TMP/rpc.out"

e2e warning FAKE_BUG=status-warning
expect_in "app_status with a warning fails" "FAIL app-status: app_status couldn't read everything: list_replicas (token_not_allowed)" "$TMP/warning.out"

e2e quota FAKE_LIMIT=0
expect_eq "no daily limit passes" 0 "$(rc_of quota)"
expect_in "no daily limit says so" "PASS usage: usage shows plan hobby, with no daily deploy limit" "$TMP/quota.out"
mkdir -p "$TMP/spent.state" && echo 5 >"$TMP/spent.state/used"
e2e spent FAKE_LIMIT=5
expect_in "no deploys left fails before deploying" "FAIL usage: 0 deploys are left today in e2e-gi42 (5 of 5 started); this run needs 1" "$TMP/spent.out"
expect_in "no deploys left: the deploy is skipped" "SKIP deploy: not run, because usage failed" "$TMP/spent.out"
expect_eq "no deploys left: none made" 5 "$(state_of spent used)"

e2e refused FAKE_BUG=deploy-refused
expect_in "a refused deploy fails" "FAIL deploy: deploy of nginx/nginx-unprivileged:1.30-alpine failed: token_not_allowed: This token doesn't have the Deploy permission." "$TMP/refused.out"
expect_in "a refused deploy is still counted" "deploys: 1 this run" "$TMP/refused.out"
expect_in "after a refused deploy, deploy-live is skipped" "SKIP deploy-live: not run, because deploy failed" "$TMP/refused.out"

e2e failed FAKE_BUG=deploy-fails
expect_in "a failed deployment fails deploy-live" "FAIL deploy-live: app_status shows dep-9 failed: crash_loop: The app exited at start." "$TMP/failed.out"

e2e slow FAKE_BUG=never-ready KX_E2E_TIMEOUT=0s
expect_in "a deployment that never goes live fails after the timeout" "FAIL deploy-live: dep-9 was still deploying after 0s (last app_status: answered)" "$TMP/slow.out"

e2e stale FAKE_BUG=stale-site
expect_in "a live deployment whose page isn't served fails" "FAIL deploy-url: https://kx-ci-e2e.example.test answered 200 without the page of nginx/nginx-unprivileged:1.30-alpine" "$TMP/stale.out"

# create_app, only with KX_E2E_CREATE_APP, and with its own token.
CREATE_TOKEN="kx_e2ecreate000000000000000000000000000000000fake"
e2e create KX_E2E_CREATE_APP=kx-e2e-new KX_E2E_CREATE_TOKEN="$CREATE_TOKEN" FAKE_CREATE_TOKEN="$CREATE_TOKEN"
expect_eq "opt-in create: the run passes" 0 "$(rc_of create)"
expect_in "opt-in create: create_app makes the app" "PASS create-app: create_app made kx-e2e-new (app-new) and started its first deploy (dep-n1), status pending" "$TMP/create.out"
expect_in "opt-in create: it goes live" "PASS create-app-live: app_status shows dep-n1 ready after" "$TMP/create.out"
expect_in "opt-in create: the app left behind is a warning" "WARN create-app: kx-e2e-new (app-new) is left in e2e-gi42: kx mcp can't delete apps, so a person must delete it in the dashboard" "$TMP/create.out"
expect_in "opt-in create: two deploys" "e2e mcp: 15 passed, 0 failed, 0 skipped; deploys: 2 this run, 98 of 100 left today" "$TMP/create.out"
expect_in "opt-in create: create_app runs with the create token" "mcp | GITHUB_ACTIONS= CI=true token=create tty=no" "$TMP/create.calls"
expect_eq "opt-in create: create_app is called once" 1 "$(grep -c '^call create_app$' "$TMP/create.calls")"
expect_not_in "opt-in create: the create token is never printed" "$CREATE_TOKEN" "$TMP/create.out"
expect_not_in "opt-in create: the e2e token is never printed" "$FAKE_TOKEN" "$TMP/create.out"

e2e create-gh GITHUB_ACTIONS=true KX_E2E_CREATE_APP=kx-e2e-new KX_E2E_CREATE_TOKEN="$CREATE_TOKEN" FAKE_CREATE_TOKEN="$CREATE_TOKEN"
expect_in "opt-in create on GitHub: the app left behind is a warning annotation" "::warning title=e2e mcp create-app::kx-e2e-new (app-new) is left in e2e-gi42" "$TMP/create-gh.out"

e2e create-onetoken KX_E2E_CREATE_APP=kx-e2e-new
expect_eq "opt-in create with the one-app e2e token fails" 1 "$(rc_of create-onetoken)"
expect_in "opt-in create with the one-app token says why" "FAIL create-app: create_app kx-e2e-new failed: token_app_mismatch: This token can't create apps" "$TMP/create-onetoken.out"
expect_not_in "opt-in create refused: nothing is left behind" "WARN create-app" "$TMP/create-onetoken.out"

e2e create-nodeploy KX_E2E_CREATE_APP=kx-e2e-new KX_E2E_CREATE_TOKEN="$CREATE_TOKEN" FAKE_CREATE_TOKEN="$CREATE_TOKEN" FAKE_BUG=create-no-deploy
expect_in "created without a deploy fails" "FAIL create-app: create_app kx-e2e-new failed: deploy_limit_reached: Kubernetix created the app (app_id app-new)" "$TMP/create-nodeploy.out"
expect_in "created without a deploy: the app left behind is a warning" "WARN create-app: kx-e2e-new was created (app id app-new) though its first deploy didn't start; a person must delete it in the dashboard" "$TMP/create-nodeploy.out"
expect_in "created without a deploy: deploy-live of the new app is skipped" "deploys: 2 this run" "$TMP/create-nodeploy.out"

e2e create-fails KX_E2E_CREATE_APP=kx-e2e-new KX_E2E_CREATE_TOKEN="$CREATE_TOKEN" FAKE_CREATE_TOKEN="$CREATE_TOKEN" FAKE_BUG=new-app-fails
expect_in "a created app whose deploy fails fails create-app-live" "FAIL create-app-live: app_status shows dep-n1 failed" "$TMP/create-fails.out"

e2e create-leak KX_E2E_CREATE_APP=kx-e2e-new KX_E2E_CREATE_TOKEN="$CREATE_TOKEN" FAKE_CREATE_TOKEN="$CREATE_TOKEN" FAKE_BUG=leak-create-token
expect_in "a printed create token fails secrets" "FAIL secrets: kx mcp printed a token in: create-app" "$TMP/create-leak.out"
expect_not_in "a printed create token is masked" "$CREATE_TOKEN" "$TMP/create-leak.out"

mkdir -p "$TMP/create-quota.state" && echo 99 >"$TMP/create-quota.state/used"
e2e create-quota KX_E2E_CREATE_APP=kx-e2e-new KX_E2E_CREATE_TOKEN="$CREATE_TOKEN" FAKE_CREATE_TOKEN="$CREATE_TOKEN"
expect_in "opt-in create needs two deploys left" "FAIL usage: 1 deploys are left today in e2e-gi42 (99 of 100 started); this run needs 2" "$TMP/create-quota.out"
expect_not_in "opt-in create with one deploy left creates nothing" "call create_app" "$TMP/create-quota.calls"

rc=0
env -i PATH="$PATH" KX_TOKEN="$FAKE_TOKEN" KX_E2E_APP=kx-ci-e2e KX_E2E_CREATE_APP=kx-ci-e2e KX_E2E_WORK="$TMP/sameapp.work" \
  bash "$SCRIPT" run "$FAKEBIN/kx" >"$TMP/sameapp.out" 2>&1 || rc=$?
expect_eq "KX_E2E_CREATE_APP naming the e2e app exits 2" 2 "$rc"
expect_in "KX_E2E_CREATE_APP naming the e2e app says why" "KX_E2E_CREATE_APP must name a new app, not kx-ci-e2e." "$TMP/sameapp.out"

# The settings the script needs.
rc=0
env -i PATH="$PATH" KX_E2E_APP=kx-ci-e2e bash "$SCRIPT" run "$FAKEBIN/kx" >"$TMP/notoken.out" 2>&1 || rc=$?
expect_eq "no KX_TOKEN exits 2" 2 "$rc"
expect_in "no KX_TOKEN says what to set" "KX_TOKEN is empty. Set it to the e2e token (the KX_E2E_TOKEN secret)." "$TMP/notoken.out"
rc=0
env -i PATH="$PATH" KX_TOKEN="$FAKE_TOKEN" bash "$SCRIPT" run "$FAKEBIN/kx" >"$TMP/noapp-env.out" 2>&1 || rc=$?
expect_eq "no KX_E2E_APP exits 2" 2 "$rc"
expect_in "no KX_E2E_APP says what to set" "KX_E2E_APP is empty." "$TMP/noapp-env.out"
rc=0
env -i PATH="$PATH" KX_TOKEN="$FAKE_TOKEN" KX_E2E_APP=kx-ci-e2e KX_E2E_TIMEOUT=soon KX_E2E_WORK="$TMP/badtime.work" \
  bash "$SCRIPT" run "$FAKEBIN/kx" >"$TMP/badtime.out" 2>&1 || rc=$?
expect_eq "a KX_E2E_TIMEOUT that isn't a time exits 2" 2 "$rc"
rc=0
bash "$SCRIPT" >"$TMP/usage.out" 2>&1 || rc=$?
expect_eq "no mode prints the usage and exits 2" 2 "$rc"
expect_in "the usage names run" "scripts/e2e_mcp_test.sh run <kx>" "$TMP/usage.out"

printf '\n%d passed, %d failed\n' "$PASSED" "$FAILED"
[ "$FAILED" -eq 0 ]
