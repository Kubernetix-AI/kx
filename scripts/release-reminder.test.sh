#!/usr/bin/env bash
# Tests for scripts/release-reminder.sh: its version guess, its URGENT checks
# and what it does with the reminder issue. They use scratch git repositories
# and fake gh, curl and govulncheck commands, so they need only bash, git, jq
# and coreutils, and no network.
# The same file is kept in Kubernetix-AI/kx and Kubernetix-AI/deploy.
# shellcheck disable=SC2016 # backticks in the expected Markdown are literal
set -euo pipefail

SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)/scripts/release-reminder.sh"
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
  if grep -qF -- "$2" "$3"; then ok "$1"; else not_ok "$1" "missing: $2" "in $3:" "$(sed -n '1,60p' "$3")"; fi
}
expect_not_in() { # NAME NEEDLE FILE
  if ! grep -qF -- "$2" "$3"; then ok "$1"; else not_ok "$1" "unexpected: $2" "$(grep -F -- "$2" "$3")"; fi
}

# ---------------------------------------------------------------------------
# The functions on their own.
# shellcheck source=release-reminder.sh disable=SC1091
source "$SCRIPT"

expect_eq "bump patch" 1.2.4 "$(bump 1.2.3 patch)"
expect_eq "bump minor" 1.3.0 "$(bump 1.2.3 minor)"
expect_eq "bump major" 2.0.0 "$(bump 1.2.3 major)"
if version_gt 1.10.0 1.9.0 && ! version_gt 1.0.0 1.0.0 && ! version_gt 1.0.0 1.0.1; then
  ok "version_gt compares versions, not strings"
else
  not_ok "version_gt compares versions, not strings"
fi

kind_case() { expect_eq "commit_kind: $1" "$2" "$(commit_kind "$1" "${3:-}")"; }
kind_case "feat: kx env" feat
kind_case "feat(deploy): --wait" feat
kind_case "feat!: drop --old" breaking
kind_case "fix(api)!: rename a --json key" breaking
kind_case "fix: with a BREAKING CHANGE footer" breaking "BREAKING CHANGE: the exit code of kx logs changed"
kind_case "fix: a bug (#12)" fix
kind_case "build(deps): Bump golang.org/x/term from 0.47.0 to 0.48.0 (#3)" deps
kind_case "chore(deps): bump actions/setup-go from 7.0.0 to 7.1.0" deps
kind_case "Bump golang.org/x/net from 0.1.0 to 0.2.0" deps
kind_case "docs: a typo" other
kind_case "feature flags are nice" other

security_case() {
  if mentions_security "$1"; then got=yes; else got=no; fi
  expect_eq "mentions_security: $1" "$2" "$got"
}
security_case "fix: bump x/net for GHSA-abcd-1234-wxyz" yes
security_case "fix: CVE-2026-12345 in the token parser" yes
security_case "fix(Security): don't log the token" yes
security_case "docs: link SECURITY.md from the README" no
security_case "fix: securityContext typo in the manifest" no
security_case "fix: a bug" no

diff_sample='+++ b/cmd/root.go
+	root.Flags().BoolVarP(&showVersion, "version", "v", false, "show which kx this is")
+	pf.StringVar(&a.orgFlag, "org", "", "use this org")
-	pf.StringVar(&a.orgFlag, "org", "", "use this `org`")
+	cmd.Flags().Duration("timeout", 0, "how long")
+		Use:     "scale <replicas>",
+	fmt.Println("version")'
expect_eq "flags and commands added in a diff" "command scale|flag --org|flag --timeout|flag --version" \
  "$(flag_and_command_names + <<<"$diff_sample" | paste -sd '|' -)"
expect_eq "flags removed in a diff" "flag --org" "$(flag_and_command_names - <<<"$diff_sample" | paste -sd '|' -)"

# ---------------------------------------------------------------------------
# The whole script, against a scratch repository whose origin has v1.0.0.

FAKEBIN="$TMP/bin"
mkdir -p "$FAKEBIN"
cat >"$FAKEBIN/gh" <<'EOF'
#!/usr/bin/env bash
# Answers the calls release-reminder.sh makes from files in $FAKE; logs them.
set -euo pipefail
echo "gh $*" >>"$FAKE/calls"
case "$1 ${2:-}" in
  "api repos/"*"/actions/workflows/ci.yml/runs?"*) cat "$FAKE/runs.json" ;;
  "api repos/Kubernetix-AI/kx/releases/latest") cat "$FAKE/kx-latest.json" ;;
  "api repos/"*"/labels/release-reminder") [ -f "$FAKE/label" ] || exit 1 ;;
  "label create") touch "$FAKE/label" ;;
  "issue list") cat "$FAKE/issues.json" ;;
  "issue create" | "issue edit")
    while [ $# -gt 0 ]; do
      case "$1" in
        --title) printf '%s\n' "$2" >"$FAKE/title" ;;
        --body-file) cp "$2" "$FAKE/body" ;;
      esac
      shift
    done
    ;;
  "issue close") ;;
  *)
    echo "fake gh: unexpected call: gh $*" >&2
    exit 1
    ;;
esac
EOF
cat >"$FAKEBIN/curl" <<'EOF'
#!/usr/bin/env bash
# Serves release files from $FAKE/release: curl ... -o FILE URL.
set -euo pipefail
out=""
url=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift ;;
    https://*) url="$1" ;;
  esac
  shift
done
[ -f "$FAKE/release/${url##*/}" ] || { echo "curl: (22) 404" >&2; exit 22; }
cp "$FAKE/release/${url##*/}" "$out"
EOF
cat >"$FAKEBIN/govulncheck" <<'EOF'
#!/usr/bin/env bash
cat "$FAKE/vuln.txt"
exit "$(cat "$FAKE/vuln-exit")"
EOF
chmod +x "$FAKEBIN"/*

n=0
# setup PRODUCT: a new case folder with a clone of an origin where v1.0.0 is
# released, CI passed on main and no reminder is open. Sets CASE, FAKE, WORK.
setup() {
  PRODUCT="$1"
  n=$((n + 1))
  CASE="$TMP/case$n"
  FAKE="$CASE/fake"
  WORK="$CASE/work"
  mkdir -p "$FAKE/release"
  git init -q --bare "$CASE/origin.git"
  git clone -q "$CASE/origin.git" "$WORK" 2>/dev/null
  cd "$WORK"
  git symbolic-ref HEAD refs/heads/main
  git config user.name test
  git config user.email test@example.com
  git config commit.gpgsign false
  git config tag.gpgsign false
  if [ "$PRODUCT" = kx ]; then
    mkdir -p cmd docs
    printf 'package cmd\n\tcmd.Flags().StringVar(&app, "app", "", "the app")\n' >cmd/root.go
    printf 'module example.com/kx\n' >go.mod
    printf '# kx\n' >README.md
    printf 'kx binary\n' >"$CASE/kx"
    tar -czf "$FAKE/release/kx_linux_amd64.tar.gz" -C "$CASE" kx
    (cd "$FAKE/release" && sha256sum kx_linux_amd64.tar.gz >checksums.txt)
  else
    mkdir -p scripts checksums
    cat >action.yml <<'YAML'
name: Deploy
inputs:
  token:
    required: true
  kx-version:
    default: "1.0.0" # pinned kx version: written by scripts/publish-action.sh
outputs:
  url:
    value: x
runs:
  using: composite
YAML
    printf '#!/bin/sh\n' >scripts/install-kx.sh
    printf '# deploy\n' >README.md
  fi
  git add -A
  git commit -qm "chore(release): first"
  git tag -a v1.0.0 -m "release 1.0.0"
  git tag -a v1.0.0-rc.1 -m "candidate" HEAD
  git push -q origin main --tags
  echo '[]' >"$FAKE/issues.json"
  echo '{"tag_name": "v1.0.0"}' >"$FAKE/kx-latest.json"
  echo "No vulnerabilities found." >"$FAKE/vuln.txt"
  echo 0 >"$FAKE/vuln-exit"
  touch "$FAKE/label" "$FAKE/calls"
  ci passed
}

# change FILE LINE MESSAGE: appends LINE to FILE, commits it with MESSAGE and
# pushes it, then records CI as passed on the new commit.
change() {
  mkdir -p "$(dirname "$1")"
  printf '%s\n' "$2" >>"$1"
  git add -A
  git commit -qm "$3"
  git push -q origin main
  ci passed
}

# ci STATE [SHA]: the newest CI run on main, on SHA (default: main's newest
# commit). STATE is passed, failed, running or none.
ci() {
  local sha="${2:-$(git rev-parse HEAD)}"
  case "$1" in
    none) echo '{"workflow_runs": []}' >"$FAKE/runs.json" ;;
    *)
      jq -n --arg sha "$sha" --arg state "$1" --arg repo "Kubernetix-AI/$PRODUCT" '{workflow_runs: [
        {head_sha: "0000000", event: "pull_request", status: "completed", conclusion: "failure",
         html_url: "https://example.com/pr-run", head_repository: {full_name: "someone/fork"}},
        {head_sha: $sha, event: "push",
         status: (if $state == "running" then "in_progress" else "completed" end),
         conclusion: (if $state == "passed" then "success" elif $state == "failed" then "failure" else null end),
         html_url: "https://example.com/ci-run", head_repository: {full_name: $repo}}]}' >"$FAKE/runs.json"
      ;;
  esac
}

# remind [ARGS]: runs the script in the case's clone; output in $CASE/out.
remind() {
  : >"$FAKE/calls"
  rm -f "$FAKE/title" "$FAKE/body"
  if (cd "$WORK" && FAKE="$FAKE" PATH="$FAKEBIN:$PATH" GITHUB_REPOSITORY="Kubernetix-AI/$PRODUCT" \
    GITHUB_STEP_SUMMARY="" bash "$SCRIPT" "$@") >"$CASE/out" 2>&1; then
    STATUS=0
  else
    STATUS=$?
  fi
}
title() { cat "$FAKE/title" 2>/dev/null || echo "(no issue written)"; }

setup kx
change cmd/version.go "// fix" "fix: kx version prints the commit (#12)"
change go.mod "require golang.org/x/term v0.48.0" "build(deps): Bump golang.org/x/term from 0.47.0 to 0.48.0 (#13)"
remind
expect_eq "kx fix and deps: exits 0" 0 "$STATUS"
expect_eq "kx fix and deps: opens Release kx 1.0.1" "Release kx 1.0.1" "$(title)"
expect_in "kx fix and deps: labels the new issue" "--label release-reminder" "$FAKE/calls"
expect_in "kx fix and deps: tag command from RELEASING.md" 'git tag -a v1.0.1 -m "kx 1.0.1"' "$FAKE/body"
expect_in "kx fix and deps: push command" "git push origin v1.0.1" "$FAKE/body"
expect_in "kx fix and deps: lists the commits" "fix: kx version prints the commit (#12)" "$FAKE/body"
expect_in "kx fix and deps: says CI passed" "CI passed on main's newest commit" "$FAKE/body"
expect_in "kx fix and deps: ignores the release candidate" "The newest release is v1.0.0." "$FAKE/body"
expect_in "kx fix and deps: govulncheck found nothing" "govulncheck finds no known vulnerabilities in the released kx 1.0.0" "$FAKE/body"
expect_not_in "kx fix and deps: not urgent" "URGENT" "$FAKE/body"

setup kx
rm "$FAKE/label"
change cmd/root.go '	root.Flags().BoolVarP(&showVersion, "version", "v", false, "show the version")' "fix: usage errors; kx --version (#11)"
remind
expect_eq "kx new flag in a fix: minor" "Release kx 1.1.0" "$(title)"
expect_in "kx new flag: says why" 'New since v1.0.0: `--version`' "$FAKE/body"
expect_in "kx: creates the label when it's missing" "gh label create release-reminder" "$FAKE/calls"

setup kx
change cmd/env.go '		Use:     "env",' "feat: kx env (#20)"
remind
expect_eq "kx feat: minor" "Release kx 1.1.0" "$(title)"
expect_in "kx feat: names the feat commit" '`feat:` commits:' "$FAKE/body"

setup kx
change cmd/deploy.go "// gone" "feat!: kx deploy no longer takes --legacy"
remind
expect_eq "kx breaking change: major" "Release kx 2.0.0" "$(title)"

setup kx
change cmd/token.go "// fix" "fix: don't print the token in errors

Fixes CVE-2026-40001."
remind
expect_eq "kx CVE in a commit message: URGENT" "URGENT: Release kx 1.0.1" "$(title)"
expect_in "kx CVE: says why" "mention a security fix" "$FAKE/body"

setup kx
change docs/x.md "see SECURITY.md" "docs: point to SECURITY.md"
remind
expect_eq "kx docs only: SECURITY.md isn't a security fix" "Release kx 1.0.1" "$(title)"
expect_in "kx docs only: says the release is optional" "this release is optional" "$FAKE/body"

setup kx
change cmd/x.go "// x" "fix: thanks @someone for the report"
printf 'Vulnerability #1: GO-2026-4242\n    A bug in x/net\n' >"$FAKE/vuln.txt"
echo 3 >"$FAKE/vuln-exit"
remind
expect_eq "kx govulncheck finds a vulnerability: URGENT" "URGENT: Release kx 1.0.1" "$(title)"
expect_in "kx govulncheck: names it" "GO-2026-4242" "$FAKE/body"
expect_not_in "kx: an @ in a commit subject can't mention anyone" "@someone" "$FAKE/body"

setup kx
change cmd/x.go "// x" "fix: something"
rm "$FAKE/release/checksums.txt"
remind
expect_eq "kx release files missing: not urgent" "Release kx 1.0.1" "$(title)"
expect_in "kx release files missing: says govulncheck couldn't check" "govulncheck couldn't check the released kx 1.0.0" "$FAKE/body"

setup kx
change cmd/x.go "// x" "fix: something"
printf 'kx binary, swapped\n' >"$CASE/kx"
tar -czf "$FAKE/release/kx_linux_amd64.tar.gz" -C "$CASE" kx
remind
expect_in "kx release archive not matching checksums.txt: not checked" "govulncheck couldn't check" "$FAKE/body"

setup kx
change cmd/x.go "// x" "fix: something"
echo '[{"number": 9}, {"number": 7}]' >"$FAKE/issues.json"
remind
expect_in "kx open reminders: updates the oldest" "gh issue edit 7 " "$FAKE/calls"
expect_in "kx open reminders: closes the duplicate" "gh issue close 9 " "$FAKE/calls"
expect_not_in "kx open reminders: never opens another" "gh issue create" "$FAKE/calls"

setup kx
echo '[{"number": 7}]' >"$FAKE/issues.json"
remind
expect_eq "kx nothing waiting: exits 0" 0 "$STATUS"
expect_in "kx nothing waiting: closes the reminder" "gh issue close 7 --repo Kubernetix-AI/kx --reason completed" "$FAKE/calls"
expect_not_in "kx nothing waiting: writes no issue" "gh issue edit" "$FAKE/calls"

setup kx
change cmd/x.go "// x" "fix: something"
ci failed
remind
expect_eq "kx CI failed on main: exits 0" 0 "$STATUS"
expect_not_in "kx CI failed on main: opens nothing" "gh issue create" "$FAKE/calls"
expect_in "kx CI failed on main: warns" "no reminder opened" "$CASE/out"

setup kx
change cmd/x.go "// x" "fix: something"
ci running
echo '[{"number": 7}]' >"$FAKE/issues.json"
remind
expect_in "kx CI running, reminder open: updates it" "gh issue edit 7 " "$FAKE/calls"
expect_in "kx CI running: says not to tag yet" "Don't tag yet" "$FAKE/body"

setup kx
before="$(git rev-parse HEAD)"
change cmd/x.go "// x" "build(deps): Bump golang.org/x/term from 0.47.0 to 0.48.0 (#14)"
ci passed "$before"
remind
expect_eq "kx no CI run on main's newest commit (auto-merge): still opens" "Release kx 1.0.1" "$(title)"
expect_in "kx no CI run on main's newest commit: says how to run CI first" "gh workflow run ci.yml --repo Kubernetix-AI/kx --ref main" "$FAKE/body"

setup kx
change cmd/x.go "// x" "fix: something"
ci none
remind
expect_not_in "kx no CI run at all: opens nothing" "gh issue create" "$FAKE/calls"

setup kx
change cmd/x.go "// x" "fix: something"
rm "$FAKE/label"
remind --dry-run
expect_eq "kx dry run: exits 0" 0 "$STATUS"
expect_eq "kx dry run: writes nothing" "" "$(grep -E 'gh (issue (create|edit|close)|label create)' "$FAKE/calls" || true)"
expect_in "kx dry run: prints the issue" "--- Release kx 1.0.1" "$CASE/out"

setup deploy
echo '{"tag_name": "v1.1.0"}' >"$FAKE/kx-latest.json"
remind
expect_eq "deploy, kx 1.1.0 released, no Action changes: opens Release deploy 1.1.0" "Release deploy 1.1.0" "$(title)"
expect_in "deploy, new kx: publish command from RELEASING.md" "scripts/publish-action.sh --push 1.1.0" "$FAKE/body"
expect_in "deploy, new kx: dry-run command" "scripts/publish-action.sh 1.1.0" "$FAKE/body"
expect_in "deploy, new kx: E2E on main before publishing" "gh workflow run e2e.yml --repo Kubernetix-AI/deploy --ref main" "$FAKE/body"
expect_in "deploy, new kx: post-publish smoke before the major tag" "gh workflow run e2e.yml --repo Kubernetix-AI/deploy --ref main -f action-ref=v1.1.0" "$FAKE/body"
expect_in "deploy, new kx: then move the major tag" "scripts/publish-action.sh --move-major --push 1.1.0" "$FAKE/body"

setup deploy
change scripts/install-kx.sh "# fix" "fix: retry downloads"
remind
expect_eq "deploy Action-only fix: next patch" "Release deploy 1.0.1" "$(title)"
expect_in "deploy Action-only fix: same kx, --action-version" "scripts/publish-action.sh --push --action-version 1.0.1 1.0.0" "$FAKE/body"

setup deploy
sed -i 's/^outputs:/  wait:\n    default: "true"\noutputs:/' action.yml
git commit -qam "feat: wait input"
git push -q origin main
ci passed
remind
expect_eq "deploy new input: still the next patch (RELEASING.md)" "Release deploy 1.0.1" "$(title)"
expect_in "deploy new input: names it" 'input `wait`' "$FAKE/body"

setup deploy
git tag -a v1.1.0 -m "release 1.1.0"
git push -q origin v1.1.0
echo '{"tag_name": "v1.1.0"}' >"$FAKE/kx-latest.json"
change scripts/install-kx.sh "# fix" "fix: retry downloads"
sed -i 's/default: "1.0.0"/default: "1.0.1"/' action.yml
git commit -qam "chore(release): pin kx 1.0.1" && git push -q origin main && ci passed
remind
expect_eq "deploy, Action 1.1.0 already out, kx 1.1.0 newer than pinned: next patch" "Release deploy 1.1.1" "$(title)"
expect_in "deploy, version taken: --action-version with the new kx" "scripts/publish-action.sh --push --action-version 1.1.1 1.1.0" "$FAKE/body"

setup deploy
echo '[{"number": 3}]' >"$FAKE/issues.json"
remind
expect_in "deploy nothing waiting: closes the reminder" "gh issue close 3 " "$FAKE/calls"

printf '\n%d passed, %d failed\n' "$PASSED" "$FAILED"
[ "$FAILED" -eq 0 ]
