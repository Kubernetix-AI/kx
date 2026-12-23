#!/usr/bin/env bash
# Tests for scripts/e2e.sh. A fake kx (with the commands of kx 1.1 or 1.2, and
# bugs to inject) and a fake curl stand in for kx and the deployed app, so the
# tests need only bash, git, jq, python3 and coreutils, and no network.
set -euo pipefail

SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)/scripts/e2e.sh"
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
# shellcheck source=e2e.sh disable=SC1091
source "$SCRIPT"

at_least() { if version_at_least "$1" "$2"; then echo yes; else echo no; fi; }
expect_eq "1.2.0 is at least 1.2" yes "$(at_least 1.2.0 1.2)"
expect_eq "1.2.0-rc.1 is at least 1.2" yes "$(at_least 1.2.0-rc.1 1.2)"
expect_eq "v1.10.3 is at least 1.2" yes "$(at_least v1.10.3 1.2)"
expect_eq "2.0.0 is at least 1.2" yes "$(at_least 2.0.0 1.2)"
expect_eq "a 1.1 pseudo-version is not at least 1.2" no "$(at_least 1.1.1-0.20261129061246-d647595d551b 1.2)"
expect_eq "0.9.0 is not at least 1.2" no "$(at_least 0.9.0 1.2)"
expect_eq "dev is not at least 1.2" no "$(at_least dev 1.2)"

now=1796083200 # 2026-12-01T00:00:00Z
expect_eq "days_until counts whole days" 88 "$(KX_E2E_NOW=$now days_until 2027-02-27T00:00:00Z)"
expect_eq "days_until is -1 for a time that has passed" -1 "$(KX_E2E_NOW=$now days_until 2026-11-30T12:00:00Z)"
expect_eq "days_until is 0 later the same day" 0 "$(KX_E2E_NOW=$now days_until 2026-12-01T18:00:00+00:00)"
if KX_E2E_NOW=$now days_until "not a date" >/dev/null 2>&1; then
  not_ok "days_until refuses what isn't a date"
else
  ok "days_until refuses what isn't a date"
fi

expect_eq "escape keeps annotations on one line" "a%25b%0Ac%0Dd" "$(escape $'a%b\nc\rd')"
expect_eq "clean drops colours and carriage returns" "Wrote Dockerfile" "$(clean $'\e[1;32mWrote\e[0m Dockerfile\r')"

# ---------------------------------------------------------------------------
# The whole run, against a fake kx and a fake app.

FAKEBIN="$TMP/fakebin"
mkdir -p "$FAKEBIN"

# The fake kx keeps the app in $FAKE_STATE and logs every call to $FAKE_LOG.
# FAKE_MODE=1.1 has the commands of kx 1.1; 1.2 adds kx env, kx scale,
# --tag, --repository and writing a Dockerfile. FAKE_BUG injects mistakes.
cat >"$FAKEBIN/kx" <<'EOF'
#!/usr/bin/env bash
set -uo pipefail
S="$FAKE_STATE"
mode="${FAKE_MODE:-1.2}"
bugs=",${FAKE_BUG:-},"
bug() { case "$bugs" in *",$1,"*) return 0 ;; esac; return 1; }
url="https://kx-ci-e2e.example.test"
printf '%s | GITHUB_ACTIONS=%s CI=%s token=%s tty=%s\n' "$*" "${GITHUB_ACTIONS:-}" "${CI:-}" \
  "$([ -n "${KX_TOKEN:-}" ] && echo set || echo unset)" "$([ -t 0 ] && echo yes || echo no)" >>"$FAKE_LOG"

json=false help=false app="" repository="" yes=false image="" nodeploy=false dryrun=false
pos=()
while [ $# -gt 0 ]; do
  case "$1" in
    --json) json=true ;;
    --help) help=true ;;
    --app) app="$2"; shift ;;
    --repository)
      if [ "$mode" = 1.1 ]; then echo "kx deploy doesn't have a --repository option." >&2; exit 2; fi
      repository="$2"; shift ;;
    --image) image="$2"; shift ;;
    --timeout | --since) shift ;;
    --yes | -y) yes=true ;;
    --no-deploy) nodeploy=true ;;
    --dry-run) dryrun=true ;;
    --set | --secret | --leave-empty) shift ;;
    *) pos+=("$1") ;;
  esac
  shift
done
cmd="${pos[0]:-}"
sub="${pos[1]:-}"

read_state() { cat "$S/$1" 2>/dev/null || echo "${2:-}"; }
# replicas is the count saved for the next deploy; live_replicas what runs.
replicas() { read_state replicas 1; }
live_replicas() { read_state live_replicas 1; }
version() { read_state version 0; }

# new_version IMAGE MARKER: a deploy that goes live.
new_version() {
  local used limit v
  used="$(read_state used 0)"
  limit="${FAKE_LIMIT:-100}"
  if [ "$used" -ge "$limit" ]; then
    echo "Your organization has started all $limit deploys it may start today." >&2
    exit 5
  fi
  echo $((used + 1)) >"$S/used"
  v=$(($(version) + 1))
  echo "$v" >"$S/version"
  printf '%s\n' "$1" >"$S/image"
  printf '%s\n' "$2" >"$S/marker"
  if [ "${3:-}" != keep-replicas ]; then replicas >"$S/live_replicas"; fi
  printf '%s %s %s\n' "$v" "$1" "$2" >>"$S/history"
  echo "✓ Live      v$v" >&2
}

# FAKE_LIMITED=COMMAND:N: the first N runs of kx COMMAND are refused with
# "too many requests", before anything changes.
if [ -n "${FAKE_LIMITED:-}" ] && [ "$cmd" = "${FAKE_LIMITED%%:*}" ] && ! $help; then
  seen="$(read_state limited 0)"
  if [ "$seen" -lt "${FAKE_LIMITED##*:}" ]; then
    echo $((seen + 1)) >"$S/limited"
    if $json; then
      echo '{"error":{"code":"rate_limited","message":"Kubernetix is getting too many requests from e2e-gi42 right now.","fix":"Wait a minute, then try again."}}' >&2
    else
      printf '%s\n' "Kubernetix is getting too many requests from e2e-gi42 right now." "Wait a minute, then try again." >&2
    fi
    exit 5
  fi
fi

unknown() {
  echo "kx has no command called \"$1\"." >&2
  if [ "$1" = deplyo ]; then echo "Did you mean: kx deploy" >&2; else echo "See every command: kx --help" >&2; fi
  if bug typo-exit-1; then exit 1; fi
  exit 2
}

if $help; then
  case "$cmd" in
    env | scale)
      if [ "$mode" != 1.1 ]; then printf 'Usage:\n  kx %s [flags]\n' "$cmd"; else printf 'Usage:\n  kx [flags]\n  kx <command>\n'; fi ;;
    import)
      if [ "$mode" = 1.4 ]; then printf 'Usage:\n  kx import FILE|- [flags]\n'; else printf 'Usage:\n  kx [flags]\n  kx <command>\n'; fi ;;
    deploy)
      printf 'Usage:\n  kx deploy [flags]\n\nOptions:\n      --app app   the app\n'
      if [ "$mode" != 1.1 ]; then printf '      --tag tag   also push the image under this tag\n      --repository repository   the repository\n'; fi ;;
    *) printf 'Usage:\n  kx [flags]\n' ;;
  esac
  exit 0
fi

case "$cmd" in
  version)
    printf '{"version":"%s","commit":"0123456789abcdef","date":"","os":"linux","arch":"amd64"}\n' "${FAKE_VERSION:-$mode.0}" ;;
  whoami)
    exp="${FAKE_EXPIRES-2027-02-27T00:00:00Z}"
    if [ -n "$exp" ]; then exp="\"$exp\""; else exp=null; fi
    printf '{"orgs":[{"org":"%s","user":"","token_prefix":"kx_fake","expires_at":%s,"ended":false,"default":true,"source":"env"}]}\n' "${FAKE_ORG:-e2e-gi42}" "$exp" ;;
  status)
    r="$(live_replicas)"
    desired=""
    if [ "$mode" != 1.1 ]; then desired=",\"desired\":$r"; fi
    printf '{"app":"%s","app_id":"app-1","live_version":%s,"url":"%s","replicas":{"ready":%s,"total":%s%s},"deploys_today":{"used":%s,"limit":%s}}\n' \
      "$app" "$(version)" "$url" "$r" "$r" "$desired" "$(read_state used 0)" "${FAKE_LIMIT:-100}" ;;
  deploy)
    if [ "${GITHUB_ACTIONS:-}" = true ] && [ "${GITHUB_EVENT_NAME:-}" = pull_request ]; then
      echo "Pull request previews aren't available yet, so kx skips pull and merge request runs." >&2
      exit 0
    fi
    ci=false
    if [ "${GITHUB_ACTIONS:-}" = true ] || [ "${CI:-}" = true ]; then ci=true; fi
    if [ -n "$image" ]; then
      new_version "$image" "<h1>Welcome to nginx!</h1>"
      if $json; then
        printf '{"app":"%s","app_id":"app-1","org":"e2e-gi42","url":"%s","deployment_id":"dep-%s","version":%s,"status":"ready","image":"%s","created_app":false}\n' \
          "$app" "$url" "$(version)" "$(version)" "$image"
      else
        echo "$url"
      fi
      exit 0
    fi
    if [ ! -f Dockerfile ]; then
      if [ "$mode" != 1.1 ] && ! $ci && [ -t 0 ] && [ -t 2 ] && ! bug no-offer; then
        printf 'This folder has no Dockerfile.\nThis looks like a static site. Create one now? [Y/n] ' >&2
        IFS= read -r answer
        case "$answer" in "" | y | Y) ;; *) exit 2 ;; esac
        printf 'FROM nginx/nginx-unprivileged:1.30-alpine\nCOPY . /usr/share/nginx/html\n' >Dockerfile
        echo "Wrote $PWD/Dockerfile:" >&2
      elif $ci && [ "$mode" != 1.1 ]; then
        echo "This folder has no Dockerfile, and kx writes one only on a terminal, outside CI." >&2
        exit 2
      else
        echo "This folder has no Dockerfile." >&2
        exit 2
      fi
    fi
    marker="$(tr '\n' ' ' <index.html)"
    repo="${repository:-$app}"
    v=$(($(version) + 1))
    digest="$(printf '%s %s' "$marker" "$v" | sha256sum | cut -c1-64)"
    image="registry.kubernetix.ai/${FAKE_ORG:-e2e-gi42}/$repo@sha256:$digest"
    tags="" version_tag=""
    if [ "$mode" != 1.1 ]; then
      commit="$(git rev-parse HEAD | cut -c1-12)"
      version_tag="$(git tag --points-at HEAD | sed -n 's/^v\{0,1\}\([0-9][0-9]*\.[0-9][0-9]*\.[0-9].*\)$/\1/p' | head -n 1)"
      if bug no-version-tag; then version_tag=""; fi
      tags="\"$commit\""
      if [ -n "$version_tag" ]; then tags="$tags,\"$version_tag\""; fi
      if bug empty-version-tag-key; then version_tag=""; fi
      tags=",\"tags\":[$tags],\"version_tag\":\"$version_tag\""
    fi
    new_version "$image" "$marker"
    if bug stale-site && $json; then printf 'an older page\n' >"$S/marker"; fi
    if $json; then
      printf '{"app":"%s","app_id":"app-1","org":"e2e-gi42","url":"%s","deployment_id":"dep-%s","version":%s,"status":"ready","image":"%s","created_app":false%s}\n' \
        "$app" "$url" "$v" "$v" "$image" "$tags"
    else
      echo "$url"
    fi ;;
  env)
    [ "$mode" != 1.1 ] || unknown env
    case "$sub" in
      "" | list)
        names="$(sed 's/.*/"&"/' "$S/env" 2>/dev/null | paste -sd, -)"
        printf '{"app":"%s","names":[%s],"values_hidden":true}\n' "$app" "$names" ;;
      set)
        pair="${pos[2]}"
        echo "${pair%%=*}" >>"$S/env"
        if bug print-value; then echo "Set ${pair}" >&2; fi
        new_version "$(read_state image)" "$(read_state marker)"
        printf '{"app":"%s","set":["%s"],"saved":true,"deployed":true,"version":%s,"url":"%s"}\n' "$app" "${pair%%=*}" "$(version)" "$url" ;;
      unset)
        grep -vxF -- "${pos[2]}" "$S/env" >"$S/env.new" || true
        mv "$S/env.new" "$S/env"
        if $nodeploy; then
          printf '{"app":"%s","unset":["%s"],"saved":true,"deployed":false}\n' "$app" "${pos[2]}"
          exit 0
        fi
        new_version "$(read_state image)" "$(read_state marker)"
        printf '{"app":"%s","unset":["%s"],"saved":true,"deployed":true,"version":%s,"url":"%s"}\n' "$app" "${pos[2]}" "$(version)" "$url" ;;
      *)
        if { bug echo-secret && ! $json; } || { bug echo-secret-json && $json; }; then
          echo "kx env has no command called \"$sub\"." >&2
        else
          echo "kx env has no command called that (kx doesn't show it: it may be a secret)." >&2
        fi
        exit 2 ;;
    esac ;;
  scale)
    [ "$mode" != 1.1 ] || unknown scale
    echo "$sub" >"$S/replicas"
    if $nodeploy; then
      printf '{"app":"%s","replicas":%s,"saved":true,"deployed":false}\n' "$app" "$sub"
      exit 0
    fi
    new_version "$(read_state image)" "$(read_state marker)"
    if bug scale-stdout; then echo "Scaled."; fi
    echo "$url" ;;
  rollback)
    $yes || { echo "kx rollback needs --yes when it can't ask first." >&2; exit 2; }
    current="$(read_state image)"
    line="$(awk -v cur="$current" '$2 != cur { l = $0 } END { print l }' "$S/history")"
    [ -n "$line" ] || { echo "There's no earlier version to roll back to." >&2; exit 4; }
    read -r _ image marker <<<"$line"
    echo "Rolling $app back." >&2
    if bug rollback-keeps-replicas; then new_version "$image" "$marker" keep-replicas; else new_version "$image" "$marker"; fi
    echo "$url" ;;
  logs)
    if ! bug no-logs; then cat "$S/requests" 2>/dev/null || true; fi ;;
  import)
    [ "$mode" = 1.4 ] || unknown import
    # refuse CODE EXIT MESSAGE: kx's error, as JSON with --json.
    refuse() {
      if $json; then printf '{"error":{"code":"%s","message":"%s"}}\n' "$1" "$3"; else echo "$3" >&2; fi
      exit "$2"
    }
    name="$(sed -n 's/^  name: //p' "$sub" | head -n 1)"
    canary="$(sed -n 's/^ *value: //p' "$sub" | head -n 1)"
    if bug import-off; then refuse import_not_available 4 "Importing Kubernetes files isn't available for e2e-gi42 yet."; fi
    if $yes && ! bug import-yes-creates; then
      refuse token_not_allowed 3 "The token in the KX_TOKEN secret can only deploy kx-ci-e2e, so it can't create apps."
    fi
    echo "We keep a copy of this file to improve import, with secret and environment variable values removed. We delete it after 90 days." >&2
    if bug import-print-canary; then echo "LOG_LEVEL is $canary" >&2; fi
    if $dryrun && $json; then
      dry=',"dry_run":true'
      if bug import-json-keys; then dry=""; fi
      printf '{"import_id":"4f6c2a8e-1b3d-4c5e-9f70-0a1b2c3d4e5f","file":{"bytes":%s,"documents":2},' "$(wc -c <"$sub")"
      printf '"apps":[{"name":"%s","kind":"Deployment","line":1,"importable":true,"chosen":true}],' "$name"
      printf '"rows":[{"label":"imported","code":"name.imported","field":"name","line":4,"creates":"app %s","reason":"from Deployment %s"}],' "$name" "$name"
      printf '"inputs_needed":[{"key":"secret.DB_URL","kind":"secret","line":40,"code":"secret.missing"}],"offer":{"shown":false,"triggers":[]},"created":null%s}\n' "$dry"
    elif $dryrun; then
      printf 'LABEL        LINE  WHAT WE CREATE  WHY\nimported     4     app %s  from Deployment %s\n' "$name" "$name"
      printf "needs input  40    secret DB_URL   DB_URL: Secret %s-db isn't in this file\n" "$name"
    elif $yes; then
      echo "$url"
    elif bug import-input-exit-0; then
      echo "Nothing was created. To create and deploy it, run again with --yes." >&2
    else
      refuse import_input_needed 2 "$name needs a value before kx can create it: secret.DB_URL."
    fi ;;
  *) unknown "$cmd" ;;
esac
EOF

# The fake curl is the deployed app: / answers with the page of the version
# that is live; any other path is a 404, written to the app's log.
cat >"$FAKEBIN/curl" <<'EOF'
#!/usr/bin/env bash
out=/dev/stdout fmt="" url=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift ;;
    -w) fmt="$2"; shift ;;
    --max-time) shift ;;
    -*) ;;
    *) url="$1" ;;
  esac
  shift
done
case "$url" in
  https://kx-ci-e2e.example.test | https://kx-ci-e2e.example.test/)
    cat "$FAKE_STATE/marker" >"$out" 2>/dev/null
    code=200 ;;
  https://kx-ci-e2e.example.test/*)
    printf '10.0.0.1 - - "GET /%s HTTP/1.1" 404\n' "${url#https://kx-ci-e2e.example.test/}" >>"$FAKE_STATE/requests"
    printf 'not found\n' >"$out"
    code=404 ;;
  *) echo "curl: (6) Could not resolve host" >&2; exit 6 ;;
esac
[ -z "$fmt" ] || printf '%s' "${fmt//%\{http_code\}/$code}"
EOF
chmod 0755 "$FAKEBIN/kx" "$FAKEBIN/curl"

FAKE_TOKEN="kx_FakeE2eToken0123456789abcdef"

# e2e MODE NAME [VAR=VALUE...]: run scripts/e2e.sh MODE against a fake app
# with a live v3 (with FRESH=yes: an app never deployed); its output goes to
# $TMP/NAME.out and its exit code to $TMP/NAME.rc.
e2e() {
  local mode="$1" name="$2"
  shift 2
  local state="$TMP/$name.state"
  mkdir -p "$state"
  if [ "${FRESH:-}" = yes ]; then
    echo 0 >"$state/version"
    : >"$state/image"
    : >"$state/marker"
    : >"$state/history"
  else
    echo 3 >"$state/version"
    echo "registry.kubernetix.ai/e2e-gi42/kx-ci-e2e@sha256:base" >"$state/image"
    echo "Welcome to nginx" >"$state/marker"
    echo "3 registry.kubernetix.ai/e2e-gi42/kx-ci-e2e@sha256:base Welcome to nginx" >"$state/history"
  fi
  : >"$state/env"
  local rc=0
  env -u GITHUB_ACTIONS -u GITHUB_STEP_SUMMARY PATH="$FAKEBIN:$PATH" FAKE_STATE="$state" FAKE_LOG="$TMP/$name.calls" \
    KX_TOKEN="$FAKE_TOKEN" KX_E2E_APP=kx-ci-e2e KX_ORG=e2e-gi42 KX_E2E_RUN=4242.1 \
    KX_E2E_WORK="$TMP/$name.work" KX_E2E_NOW=1796083200 KX_E2E_POLL_TRIES=2 KX_E2E_POLL_SECONDS=0 \
    "$@" bash "$SCRIPT" "$mode" "$FAKEBIN/kx" >"$TMP/$name.out" 2>&1 || rc=$?
  echo "$rc" >"$TMP/$name.rc"
}
rc_of() { cat "$TMP/$1.rc"; }
state_of() { cat "$TMP/$1.state/$2" 2>/dev/null; }

echo "# too many requests: the command is run again after a wait"
e2e run limited FAKE_LIMITED=rollback:2 KX_E2E_RATE_SECONDS=0
expect_eq "limited twice: the run passes" 0 "$(rc_of limited)"
expect_in "limited twice: rollback passes on the third try" "PASS rollback:" "$TMP/limited.out"
expect_eq "limited twice: two waits are warned about" 2 "$(grep -c '^WARN rollback: Kubernetix answered "too many requests"; waiting 0s, then running kx rollback again' "$TMP/limited.out")"
expect_eq "limited twice: kx rollback ran three times" 3 "$(grep -c '^rollback ' "$TMP/limited.calls")"
expect_eq "limited twice: still 5 deploys" 5 "$(state_of limited used)"
expect_not_in "limited twice: nothing fails" "FAIL " "$TMP/limited.out"
e2e run limited-out FAKE_LIMITED=rollback:9 KX_E2E_RATE_SECONDS=0
expect_eq "limited every time: the run fails" 1 "$(rc_of limited-out)"
expect_in "limited every time: rollback fails with kx's words" "FAIL rollback: kx rollback --yes exited 5: Kubernetix is getting too many requests from e2e-gi42 right now." "$TMP/limited-out.out"
expect_eq "limited every time: kx rollback ran 3 times, no more" 3 "$(grep -c '^rollback ' "$TMP/limited-out.calls")"
e2e run limited-env FAKE_LIMITED=env:1 KX_E2E_RATE_SECONDS=0 KX_E2E_RATE_TRIES=1
expect_eq "one try: the run fails at the first refusal" 1 "$(rc_of limited-env)"
expect_not_in "one try: no wait" "WARN env-set: Kubernetix answered" "$TMP/limited-env.out"

echo "# kx 1.2: every check runs and passes"
e2e run full
expect_eq "kx 1.2: the run passes" 0 "$(rc_of full)"
for line in "PASS version: kx 1.2.0" "PASS token:" "PASS mistyped-command:" "PASS secret-not-echoed:" \
  "PASS quota:" "PASS no-dockerfile-in-ci:" "PASS generate:" "PASS generate-live:" "PASS deploy:" \
  "PASS version-tag:" "PASS repository:" "PASS deploy-live:" "PASS env-set:" "PASS env-list:" \
  "PASS env-unset:" "PASS scale-2:" "PASS scale-1:" "PASS rollback:" "PASS status:" "PASS logs:"; do
  expect_in "kx 1.2: ${line%%:*}" "$line" "$TMP/full.out"
done
expect_not_in "kx 1.2: nothing fails" "FAIL " "$TMP/full.out"
expect_eq "kx 1.2: only kx 1.4's import is skipped" "SKIP import: kx 1.2.0 has no kx import (kx 1.4 added it), so this check is skipped" "$(grep 'SKIP ' "$TMP/full.out")"
expect_in "kx 1.2: the summary counts the checks and the deploys" "e2e: 20 passed, 0 failed, 1 skipped; deploys: 5 this run, 95 of 100 left today in e2e-gi42" "$TMP/full.out"
expect_not_in "kx 1.2: kx import isn't run" "import k8s.yaml" "$TMP/full.calls"
expect_eq "kx 1.2: the platform saw 5 deploys" 5 "$(state_of full used)"
expect_not_in "kx 1.2: no --image deploy once kx wrote a Dockerfile" "--image" "$TMP/full.calls"
expect_in "kx 1.2: kx env unset only saves" "env unset KX_E2E_VAR --app kx-ci-e2e --no-deploy --json" "$TMP/full.calls"
expect_in "kx 1.2: kx scale 1 only saves" "scale 1 --app kx-ci-e2e --no-deploy --json" "$TMP/full.calls"
expect_in "kx 1.2: the rollback applied the saved replica count" "NOTE rollback: the rollback applied the saved 1 replica" "$TMP/full.out"
expect_eq "kx 1.2: one replica runs at the end" 1 "$(state_of full live_replicas)"
expect_in "kx 1.2: the version tag is the run's" "0.0.0-e2e.4242.1" "$TMP/full.out"
expect_not_in "kx 1.2: the token is never printed" "$FAKE_TOKEN" "$TMP/full.out"
expect_not_in "kx 1.2: the variable's value is never printed by kx" "Set KX_E2E_VAR=" "$TMP/full.out"
expect_eq "kx 1.2: the app ends with one replica" 1 "$(state_of full replicas)"
expect_eq "kx 1.2: the app ends without the e2e variable" "" "$(state_of full env)"
expect_eq "kx 1.2: rollback put back the generated site" "kx-e2e-4242.1 generated" "$(state_of full marker | grep -o 'kx-e2e-4242.1 generated')"
expect_in "kx 1.2: --repository pushes to the e2e repository" "e2e-gi42/kx-ci-e2e-repository@sha256:" "$TMP/full.state/history"
if grep -v '^version\|--help' "$TMP/full.calls" | grep -E '^(deploy|status|env|scale|rollback|logs|whoami)' | grep -q 'GITHUB_ACTIONS=[^ ]'; then
  not_ok "kx 1.2: kx never sees GITHUB_ACTIONS" "$(grep 'GITHUB_ACTIONS=[^ ]' "$TMP/full.calls")"
else
  ok "kx 1.2: kx never sees GITHUB_ACTIONS"
fi
expect_in "kx 1.2: the Dockerfile is written on a terminal, outside CI" "deploy --app kx-ci-e2e --timeout 8m | GITHUB_ACTIONS= CI= token=set tty=yes" "$TMP/full.calls"
expect_in "kx 1.2: CI deploys run with CI=true" "deploy --app kx-ci-e2e --json --timeout 8m --repository kx-ci-e2e-repository | GITHUB_ACTIONS= CI=true" "$TMP/full.calls"
if [ -f "$TMP/full.work/site/Dockerfile" ]; then ok "kx 1.2: the generated Dockerfile is in the site folder"; else not_ok "kx 1.2: the generated Dockerfile is in the site folder"; fi

echo "# a pull request run on GitHub: kx must still deploy"
e2e run pr GITHUB_ACTIONS=true GITHUB_EVENT_NAME=pull_request GITHUB_STEP_SUMMARY="$TMP/pr.summary"
expect_eq "pull request: the run passes (kx runs as a generic CI)" 0 "$(rc_of pr)"
expect_in "pull request: the job summary has a table" "| PASS | deploy |" "$TMP/pr.summary"
expect_in "pull request: the summary counts the checks" "20 passed, 0 failed, 1 skipped; deploys: 5 this run" "$TMP/pr.summary"

echo "# kx 1.4: kx import reads a file, prints no value from it, and creates nothing"
e2e run v14 FAKE_MODE=1.4
expect_eq "kx 1.4: the run passes" 0 "$(rc_of v14)"
for line in "PASS version: kx 1.4.0" "PASS import-dry-run: kx import --dry-run showed 2 rows for app kx-e2e-import-4242-1" \
  "PASS import-json:" "PASS import-input:" "PASS import-yes:" "PASS env-set:" "PASS logs:"; do
  expect_in "kx 1.4: ${line%%:*}" "$line" "$TMP/v14.out"
done
expect_not_in "kx 1.4: nothing fails" "FAIL " "$TMP/v14.out"
expect_not_in "kx 1.4: nothing is skipped" "SKIP " "$TMP/v14.out"
expect_in "kx 1.4: the summary counts the checks; kx import doesn't deploy" "e2e: 24 passed, 0 failed, 0 skipped; deploys: 5 this run" "$TMP/v14.out"
expect_in "kx 1.4: kx import runs as any CI, with the token" "import k8s.yaml --dry-run | GITHUB_ACTIONS= CI=true token=set tty=no" "$TMP/v14.calls"
expect_in "kx 1.4: --yes is tried" "import k8s.yaml --yes --json |" "$TMP/v14.calls"
expect_in "kx 1.4: the file has a value in a Secret's data" "kind: Secret" "$TMP/v14.work/import/k8s.yaml"
expect_in "kx 1.4: and an input kx must ask for" "name: kx-e2e-import-4242-1-db" "$TMP/v14.work/import/k8s.yaml"
canary="$(sed -n 's/^ *value: \(kxcanary-[0-9a-f]*\)-env$/\1/p' "$TMP/v14.work/import/k8s.yaml")"
expect_eq "kx 1.4: the file's values are a random canary" 25 "${#canary}"
expect_in "kx 1.4: the Secret's data is base64" "api-key: $(printf '%s-data' "$canary" | base64 | tr -d '\n')" "$TMP/v14.work/import/k8s.yaml"
expect_not_in "kx 1.4: the canary is never in the run's output" "$canary" "$TMP/v14.out"
if command -v python3 >/dev/null && python3 -c 'import yaml' 2>/dev/null; then
  expect_eq "kx 1.4: the file is YAML with two objects" "Deployment Secret" \
    "$(python3 -c 'import sys, yaml; print(" ".join(d["kind"] for d in yaml.safe_load_all(open(sys.argv[1]))))' "$TMP/v14.work/import/k8s.yaml")"
fi

echo "# kx import's mistakes"
e2e run import-canary FAKE_MODE=1.4 FAKE_BUG=import-print-canary
expect_eq "a printed canary fails the run" 1 "$(rc_of import-canary)"
for step in import-dry-run import-json import-input; do
  expect_in "a printed canary fails $step" "FAIL $step: kx import" "$TMP/import-canary.out"
done
e2e run import-off FAKE_MODE=1.4 FAKE_BUG=import-off
expect_in "an organization Kubernetix doesn't import for fails, and says what's needed" \
  "FAIL import-dry-run: kx import --dry-run exited 4: Importing Kubernetes files isn't available for e2e-gi42 yet. Kubernetix must import files for e2e-gi42 (YAML_IMPORT, and the organization on YAML_IMPORT_ORGS)" "$TMP/import-off.out"
expect_not_in "after that, the other import checks aren't run" "import-json" "$TMP/import-off.out"
e2e run import-keys FAKE_MODE=1.4 FAKE_BUG=import-json-keys
expect_in "--json without dry_run fails" "FAIL import-json:" "$TMP/import-keys.out"
e2e run import-input FAKE_MODE=1.4 FAKE_BUG=import-input-exit-0
expect_in "a missing input in CI must exit 2" "FAIL import-input: kx import in CI with an input missing exited 0" "$TMP/import-input.out"
e2e run import-yes FAKE_MODE=1.4 FAKE_BUG=import-yes-creates
expect_in "--yes with a token for one app must exit 3" "FAIL import-yes: kx import --yes with a token for one app exited 0" "$TMP/import-yes.out"
e2e run import-missing FAKE_MODE=1.2 FAKE_VERSION=1.4.0
expect_in "a kx 1.4.0 without kx import fails" "FAIL import: kx 1.4.0 has no kx import, which kx 1.4 added" "$TMP/import-missing.out"

echo "# kx 1.1: kx 1.2's checks are skipped"
e2e run old FAKE_MODE=1.1 FAKE_VERSION=1.1.1-0.20261129061246-d647595d551b
expect_eq "kx 1.1: the run passes" 0 "$(rc_of old)"
for step in generate version-tag repository env scale; do
  expect_in "kx 1.1: $step is skipped" "SKIP $step: kx 1.1.1-0.20261129061246-d647595d551b has no" "$TMP/old.out"
done
GITHUB_ACTIONS=true e2e run old-gh FAKE_MODE=1.1 FAKE_VERSION=1.1.0 GITHUB_ACTIONS=true
expect_in "kx 1.1: a skip is a notice on GitHub" "::notice title=e2e env::" "$TMP/old-gh.out"
for line in "PASS deploy-image:" "PASS deploy:" "PASS deploy-live:" "PASS rollback: kx rollback --yes put the image deployed with --image back" \
  "PASS status:" "PASS logs:" "PASS no-dockerfile-in-ci:"; do
  expect_in "kx 1.1: ${line%%:*}" "$line" "$TMP/old.out"
done
expect_not_in "kx 1.1: nothing fails" "FAIL " "$TMP/old.out"
expect_in "kx 1.1: three deploys" "deploys: 3 this run, 97 of 100 left today" "$TMP/old.out"
expect_eq "kx 1.1: rollback puts the --image deploy back" "<h1>Welcome to nginx!</h1>" "$(state_of old marker)"
expect_in "kx 1.1: --image deploys the base image" "deploy --app kx-ci-e2e --image nginx/nginx-unprivileged:1.30-alpine --json" "$TMP/old.calls"

echo "# kx 1.2 or newer must have kx 1.2's features"
e2e run missing FAKE_MODE=1.1 FAKE_VERSION=1.2.0
expect_eq "a kx 1.2.0 without them fails" 1 "$(rc_of missing)"
expect_in "a kx 1.2.0 without kx env fails" "FAIL env: kx 1.2.0 has no kx env, which kx 1.2 added" "$TMP/missing.out"
expect_in "a kx 1.2.0 that doesn't offer a Dockerfile fails" "FAIL generate: kx 1.2.0 has no offer to write a Dockerfile" "$TMP/missing.out"

echo "# mistakes kx could make"
e2e run echo FAKE_BUG=echo-secret
expect_eq "a secret repeated in an error fails the run" 1 "$(rc_of echo)"
expect_in "a secret repeated in an error is named" "FAIL secret-not-echoed: kx printed the value" "$TMP/echo.out"
e2e run echo-json FAKE_BUG=echo-secret-json
expect_in "a secret repeated in a --json error fails too" "FAIL secret-not-echoed: kx printed the value" "$TMP/echo-json.out"

e2e run value FAKE_BUG=print-value
expect_in "a printed variable value fails env-set" "FAIL env-set: kx env set printed the variable's value" "$TMP/value.out"
expect_eq "after a failed change, the app still ends without the variable (cleanup's job)" "KX_E2E_VAR" "$(state_of value env)"
expect_in "after a failed change, later changes are skipped" "SKIP scale-2: not run, because env-set failed" "$TMP/value.out"
expect_in "after a failed change, the deploys it made are still counted" "deploys: 3 this run" "$TMP/value.out"

e2e run typo FAKE_BUG=typo-exit-1
expect_in "a mistyped command must exit 2" "FAIL mistyped-command: kx deplyo exited 1" "$TMP/typo.out"

e2e run stale FAKE_BUG=stale-site
expect_in "a deploy whose page isn't served fails" "FAIL deploy-live:" "$TMP/stale.out"

e2e run notag FAKE_BUG=no-version-tag
expect_in "a missing version tag fails" "FAIL version-tag:" "$TMP/notag.out"
e2e run notagkey FAKE_BUG=empty-version-tag-key
expect_in "an empty version_tag fails even when tags has the version" "FAIL version-tag:" "$TMP/notagkey.out"

e2e run noisy FAKE_BUG=scale-stdout
expect_in "standard output must be only the URL" "FAIL scale-2: standard output should be only the URL" "$TMP/noisy.out"

e2e run nologs FAKE_BUG=no-logs
expect_in "logs without the run's request fail" "FAIL logs:" "$TMP/nologs.out"

e2e run nooffer FAKE_BUG=no-offer
expect_in "a kx 1.2 that doesn't offer a Dockerfile fails" "FAIL generate: kx 1.2.0 has no offer to write a Dockerfile" "$TMP/nooffer.out"

echo "# the token"
e2e run soon FAKE_EXPIRES=2026-12-08T00:00:00Z GITHUB_ACTIONS=true
expect_eq "a token expiring in 7 days still passes" 0 "$(rc_of soon)"
expect_in "a token expiring in 7 days is a warning" "::warning title=e2e token::KX_TOKEN expires on 2026-12-08, in 7 days" "$TMP/soon.out"
e2e run fine FAKE_EXPIRES=2026-12-20T00:00:00Z GITHUB_ACTIONS=true
expect_not_in "a token expiring in 19 days is no warning" "::warning" "$TMP/fine.out"
e2e run never FAKE_EXPIRES=""
expect_in "a token that never expires passes" "PASS token: KX_TOKEN works for e2e-gi42 and never expires" "$TMP/never.out"
e2e run expired FAKE_EXPIRES=2026-11-30T00:00:00Z
expect_eq "an expired token fails" 1 "$(rc_of expired)"
expect_in "an expired token says so" "FAIL token: KX_TOKEN expired on 2026-11-30" "$TMP/expired.out"
e2e run otherorg KX_ORG=acme-corp
expect_in "a token for another organization fails" "FAIL token: KX_TOKEN is for e2e-gi42, not acme-corp" "$TMP/otherorg.out"

echo "# deploys left today"
e2e run quota FAKE_LIMIT=4
expect_eq "too few deploys left fails before deploying" 1 "$(rc_of quota)"
expect_in "too few deploys left says how many" "FAIL quota: only 4 of 4 deploys are left today in e2e-gi42; this run needs 5" "$TMP/quota.out"
expect_in "too few deploys left: none made" "deploys: 0 this run" "$TMP/quota.out"
e2e run quota-ok FAKE_LIMIT=5
expect_eq "exactly enough deploys left is enough" 0 "$(rc_of quota-ok)"
expect_eq "too few deploys left deploys nothing" 3 "$(state_of quota version)"

echo "# cleanup"
e2e cleanup dirty
expect_eq "cleanup of a clean app passes" 0 "$(rc_of dirty)"
expect_eq "cleanup of a clean app deploys nothing" 3 "$(state_of dirty version)"
e2e cleanup messy-first
# e2e rebuilds the state, so make it dirty between two runs of cleanup.
echo KX_E2E_VAR >"$TMP/messy-first.state/env"
echo 2 >"$TMP/messy-first.state/replicas"
echo 2 >"$TMP/messy-first.state/live_replicas"
env -u GITHUB_ACTIONS PATH="$FAKEBIN:$PATH" FAKE_STATE="$TMP/messy-first.state" FAKE_LOG="$TMP/messy.calls" \
  KX_TOKEN="$FAKE_TOKEN" KX_E2E_APP=kx-ci-e2e KX_ORG=e2e-gi42 KX_E2E_RUN=4242.1 KX_E2E_WORK="$TMP/messy.work" \
  KX_E2E_POLL_TRIES=2 KX_E2E_POLL_SECONDS=0 bash "$SCRIPT" cleanup "$FAKEBIN/kx" >"$TMP/messy.out" 2>&1 && rc=0 || rc=$?
expect_eq "cleanup of a changed app passes" 0 "$rc"
expect_eq "cleanup removes the e2e variable" "" "$(cat "$TMP/messy-first.state/env")"
expect_eq "cleanup scales back to one replica" 1 "$(cat "$TMP/messy-first.state/replicas")"
expect_in "cleanup says what it left" "PASS cleanup: kx-ci-e2e is live at v5" "$TMP/messy.out"
expect_in "cleanup counts its deploys" "deploys: 2 this run" "$TMP/messy.out"

# A rollback that keeps the live replica count leaves 2 running with 1
# saved; the cleanup's kx scale 1 deploys that.
e2e run keeps FAKE_BUG=rollback-keeps-replicas
expect_eq "a rollback that keeps 2 replicas still passes" 0 "$(rc_of keeps)"
expect_in "a rollback that keeps 2 replicas says the cleanup scales" "NOTE rollback: kx-ci-e2e runs 2 replicas after the rollback; the cleanup scales it to 1" "$TMP/keeps.out"
env -u GITHUB_ACTIONS PATH="$FAKEBIN:$PATH" FAKE_STATE="$TMP/keeps.state" FAKE_LOG="$TMP/keeps.calls" \
  KX_TOKEN="$FAKE_TOKEN" KX_E2E_APP=kx-ci-e2e KX_ORG=e2e-gi42 KX_E2E_RUN=4242.1 KX_E2E_WORK="$TMP/keeps.work" \
  KX_E2E_POLL_TRIES=2 KX_E2E_POLL_SECONDS=0 bash "$SCRIPT" cleanup "$FAKEBIN/kx" >"$TMP/keeps-cleanup.out" 2>&1 && rc=0 || rc=$?
expect_eq "then the cleanup passes" 0 "$rc"
expect_eq "then one replica runs" 1 "$(state_of keeps live_replicas)"
expect_in "the cleanup says it scaled" "scaled from 2 to 1" "$TMP/keeps-cleanup.out"

echo "# a new app, with nothing deployed before"
FRESH=yes e2e run fresh FAKE_MODE=1.1 FAKE_VERSION=1.1.0
expect_eq "a new app: the run passes" 0 "$(rc_of fresh)"
expect_in "a new app: rollback has the --image deploy to go back to" "PASS rollback:" "$TMP/fresh.out"
FRESH=yes e2e run fresh12
expect_eq "a new app, kx 1.2: the run passes" 0 "$(rc_of fresh12)"

echo "# usage"
if KX_TOKEN="" KX_E2E_APP=kx-ci-e2e bash "$SCRIPT" run "$FAKEBIN/kx" >"$TMP/notoken.out" 2>&1; then
  not_ok "an empty KX_TOKEN is refused"
else
  expect_in "an empty KX_TOKEN is refused" "KX_TOKEN is empty" "$TMP/notoken.out"
fi
if KX_TOKEN="$FAKE_TOKEN" KX_E2E_APP=kx-ci-e2e KX_E2E_RUN="1;id" bash "$SCRIPT" run "$FAKEBIN/kx" >"$TMP/badrun.out" 2>&1; then
  not_ok "a KX_E2E_RUN that isn't digits and dots is refused"
else
  expect_in "a KX_E2E_RUN that isn't digits and dots is refused" "KX_E2E_RUN" "$TMP/badrun.out"
fi
if bash "$SCRIPT" frobnicate >"$TMP/usage.out" 2>&1; then
  not_ok "an unknown mode is refused"
else
  expect_in "an unknown mode is refused" "Usage: scripts/e2e.sh" "$TMP/usage.out"
fi

printf '\n%d passed, %d failed\n' "$PASSED" "$FAILED"
[ "$FAILED" -eq 0 ]
