#!/usr/bin/env bash
# release-reminder.sh: keep one "Release <name> <version>" issue up to date.
#
# Usage: scripts/release-reminder.sh [--dry-run]
#
# The Release reminder workflow runs it every Monday. It never creates a tag
# or a release: it tells a repository admin, in one open issue labelled
# "release-reminder", what is waiting to be released and how to release it.
#
#  1. Finds the newest release tag vX.Y.Z (release candidates and the
#     Action's major tag don't count) and the commits on main since then.
#     For the Action, a kx release newer than the one it pins also counts.
#  2. Reads the CI workflow's runs on main.
#  3. Suggests the next version and says why. The issue is marked URGENT when
#     a commit since the tag mentions a security fix (GHSA-, CVE-, "security"),
#     or, for kx, when govulncheck finds a vulnerability in the released kx.
#  4. Nothing waiting: closes the open reminder. Something waiting and CI
#     passed on main: opens the reminder, or updates the open one. CI not
#     passed: only updates an open reminder, to say not to tag yet.
#
# --dry-run prints what it would do and the issue, and changes nothing.
# Needs git (a clone with main's full history and the tags), gh, jq, curl
# and, for kx, govulncheck on PATH (without it, that check is skipped); and
# GH_TOKEN and GITHUB_REPOSITORY in the environment.
# The same file is kept in Kubernetix-AI/kx and Kubernetix-AI/deploy.
set -euo pipefail

LABEL=release-reminder
MAIN=refs/remotes/origin/main
STABLE='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'
SECURITY='GHSA(-[0-9a-z]{4}){3}|CVE-[0-9]{4}-[0-9]+|\bsecurity\b'
KX_REPO=Kubernetix-AI/kx
KX_RELEASES=https://github.com/Kubernetix-AI/kx/releases/download
MAX_LISTED=50
# U+2060 WORD JOINER: put after "@" in commit subjects so they can't mention anyone.
WJ=$'\xe2\x81\xa0'

note() { echo "release-reminder: $*" >&2; }
die() {
  note "$*"
  exit 1
}

# latest_release_tag: the highest vX.Y.Z tag, or nothing.
latest_release_tag() {
  git tag -l 'v*' | grep -E "$STABLE" | sort -V | tail -n 1 || true
}

# bump VERSION LEVEL: VERSION with its major, minor or patch number raised.
bump() {
  local major minor patch
  IFS=. read -r major minor patch <<<"$1"
  case "$2" in
    major) echo "$((major + 1)).0.0" ;;
    minor) echo "$major.$((minor + 1)).0" ;;
    patch) echo "$major.$minor.$((patch + 1))" ;;
    *) die "bump: unknown level $2" ;;
  esac
}

# version_gt A B: A is a higher version than B.
version_gt() {
  [ "$1" != "$2" ] && [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | tail -n 1)" = "$1" ]
}

# commit_kind SUBJECT BODY: breaking, feat, fix, deps or other, from the
# conventional-commit type in SUBJECT ("feat!:" and a "BREAKING CHANGE:"
# footer mean breaking; Dependabot's "build(deps): Bump ..." means deps).
commit_kind() {
  local breaking='^[A-Za-z]+(\([^)]*\))?!:' feat='^feat(\([^)]*\))?:' fix='^fix(\([^)]*\))?:'
  local deps='^[A-Za-z]+\(deps(-dev)?\):|^[Bb]ump '
  if [[ $1 =~ $breaking ]] || grep -qE '^BREAKING[ -]CHANGE:' <<<"$2"; then
    echo breaking
  elif [[ $1 =~ $feat ]]; then
    echo feat
  elif [[ $1 =~ $deps ]]; then
    echo deps
  elif [[ $1 =~ $fix ]]; then
    echo fix
  else
    echo other
  fi
}

# mentions_security MESSAGE: MESSAGE mentions a security fix. A link to
# SECURITY.md doesn't count.
mentions_security() {
  grep -qiE "$SECURITY" <<<"${1//SECURITY.md/}"
}

# flag_and_command_names SIGN: the flags and commands defined on the lines of
# a Go diff (stdin) that start with SIGN (+ or -), as "flag --name" and
# "command name".
flag_and_command_names() {
  local types='Bool|String|Int|Int64|Uint|Float64|Duration|StringSlice|StringArray|StringToString|Count'
  { grep -E "^[$1][^$1]" || true; } | sed -nE \
    -e "s/.*\\.($types)VarP?\\([^,]+, \"([a-z0-9][a-z0-9-]*)\".*/flag --\\2/p" \
    -e "s/.*Flags\\(\\)\\.($types)P?\\(\"([a-z0-9][a-z0-9-]*)\".*/flag --\\2/p" \
    -e 's/.*Use:[[:space:]]*"([a-z][a-z0-9-]*).*/command \1/p' | sort -u
}

# action_inputs_outputs REF: "input NAME" and "output NAME" for each in REF's action.yml.
action_inputs_outputs() {
  { git show "$1:action.yml" 2>/dev/null || true; } | awk '
    /^[^ #]/ { section = "" }
    /^inputs:/ { section = "input"; next }
    /^outputs:/ { section = "output"; next }
    section != "" && /^  [A-Za-z0-9_-]+:/ { name = $1; sub(/:$/, "", name); print section " " name }
  ' | sort -u
}

# new_interface TAG: the flags and commands (kx) or inputs and outputs (the
# Action) that main has and TAG didn't, one per line.
new_interface() {
  case "$PRODUCT" in
    kx)
      local diff
      diff="$(git diff -U0 "$1" "$MAIN" -- 'cmd/*.go' ':(exclude)cmd/*_test.go')"
      comm -13 <(flag_and_command_names - <<<"$diff") <(flag_and_command_names + <<<"$diff")
      ;;
    deploy) comm -13 <(action_inputs_outputs "$1") <(action_inputs_outputs "$MAIN") ;;
  esac
}

# shipped_changes TAG: the files changed since TAG that are part of what
# users run: kx's code (not its tests), or the Action and its scripts.
shipped_changes() {
  case "$PRODUCT" in
    kx) git diff --name-only "$1" "$MAIN" -- '*.go' ':(exclude)*_test.go' go.mod go.sum .goreleaser.yaml ;;
    deploy) git diff --name-only "$1" "$MAIN" -- action.yml scripts/install-kx.sh scripts/deploy.sh checksums ;;
  esac
}

# pinned_kx: the kx version the Action on main runs by default.
pinned_kx() {
  git show "$MAIN:action.yml" | sed -nE 's/^ *default: "([^"]+)" # pinned kx version.*/\1/p' | head -n 1
}

# latest_kx: the newest stable kx release, without the "v".
latest_kx() {
  gh api "repos/$KX_REPO/releases/latest" | jq -r '.tag_name // empty' | sed 's/^v//'
}

# read_ci SHA: sets CI_STATE, CI_SHA, CI_URL, CI_CONCLUSION and READY from the
# newest CI run on main for SHA, or else the newest CI run on main.
# CI_STATE is passed, running or failed for a run on SHA; not-run when SHA has
# no run but the newest run passed; running or failed after an older run;
# none without any run. READY is true for passed and not-run.
read_ci() {
  local line
  line="$(gh api "repos/$REPO/actions/workflows/ci.yml/runs?branch=main&per_page=50" | jq -r --arg repo "$REPO" --arg sha "$1" '
    [.workflow_runs[] | select(.head_repository.full_name == $repo and (.event == "push" or .event == "workflow_dispatch"))]
    | (map(select(.head_sha == $sha)) | first) as $own
    | ($own // first) as $run
    | if $run == null then "none\t-\t-\t-"
      else [
        (if $run.status != "completed" then "running"
         elif $run.conclusion != "success" then "failed"
         elif $own == null then "not-run"
         else "passed" end),
        $run.head_sha, $run.html_url, ($run.conclusion // "-")] | join("\t")
      end')"
  IFS=$'\t' read -r CI_STATE CI_SHA CI_URL CI_CONCLUSION <<<"$line"
  case "$CI_STATE" in
    passed | not-run) READY=true ;;
    *) READY=false ;;
  esac
}

# vulncheck TAG: runs govulncheck on the published linux/amd64 kx of TAG,
# after checking its checksum. Sets VULN_STATE (clean, found or error) and
# VULN_IDS.
vulncheck() {
  local dir out code=0
  VULN_IDS=""
  dir="$(mktemp -d)"
  if ! curl -fsSL --proto '=https' --tlsv1.2 --retry 3 -o "$dir/checksums.txt" "$KX_RELEASES/$1/checksums.txt" ||
    ! curl -fsSL --proto '=https' --tlsv1.2 --retry 3 -o "$dir/kx_linux_amd64.tar.gz" "$KX_RELEASES/$1/kx_linux_amd64.tar.gz" ||
    ! (cd "$dir" && grep -E '^[0-9a-f]{64}  kx_linux_amd64\.tar\.gz$' checksums.txt | sha256sum --strict -c - >/dev/null) ||
    ! tar -xzf "$dir/kx_linux_amd64.tar.gz" -C "$dir" kx; then
    note "couldn't download and check kx $1 for govulncheck"
    VULN_STATE=error
    rm -rf "$dir"
    return
  fi
  out="$(govulncheck -mode=binary "$dir/kx" 2>&1)" || code=$?
  rm -rf "$dir"
  case "$code" in
    0) VULN_STATE=clean ;;
    3)
      VULN_STATE=found
      VULN_IDS="$(grep -oE 'GO-[0-9]{4}-[0-9]+' <<<"$out" | sort -u | paste -sd ' ' -)"
      ;;
    *)
      note "govulncheck failed: $out"
      VULN_STATE=error
      ;;
  esac
}

# suggest TAG: sets LEVEL, NEXT and WHY (markdown list items) from the
# commits in COMMITS, the interface added since TAG and, for the Action,
# NEW_KX.
suggest() {
  local last="${1#v}" c subject kind breaking=() feats=() iface
  for c in "${COMMITS[@]}"; do
    subject="$(git log -1 --format=%s "$c")"
    kind="$(commit_kind "$subject" "$(git log -1 --format=%b "$c")")"
    case "$kind" in
      breaking) breaking+=("${c:0:7}") ;;
      feat) feats+=("${c:0:7}") ;;
    esac
  done
  # shellcheck disable=SC2016 # the backticks are Markdown
  iface="$(new_interface "$1" | sed 's/^flag \(.*\)/`\1`/; s/^command \(.*\)/command `\1`/; s/^input \(.*\)/input `\1`/; s/^output \(.*\)/output `\1`/' | paste -sd ',' - | sed 's/,/, /g')"
  WHY=""

  if [ "$PRODUCT" = deploy ] && [ -n "$NEW_KX" ]; then
    LEVEL="kx"
    NEXT="$NEW_KX"
    WHY+="- kx $NEW_KX is released, and the Action still pins kx $PINNED_KX. By default the Action's version is the kx version it pins (docs/RELEASING.md, \"Versions\")."$'\n'
    if ! version_gt "$NEXT" "$last"; then
      NEXT="$(bump "$last" patch)"
      WHY+="- Action $NEW_KX or later is already released, so this release takes the next patch version, $NEXT."$'\n'
    fi
  elif [ "${#breaking[@]}" -gt 0 ]; then
    LEVEL="major"
    NEXT="$(bump "$last" major)"
    WHY+="- ${breaking[*]} marked as a breaking change (\`!:\` or \`BREAKING CHANGE:\`): anything that can break a script or workflow that works today needs a new major version. Make sure that is what you want before tagging."$'\n'
  elif [ "$PRODUCT" = kx ] && { [ "${#feats[@]}" -gt 0 ] || [ -n "$iface" ]; }; then
    LEVEL="minor"
    NEXT="$(bump "$last" minor)"
    [ "${#feats[@]}" -eq 0 ] || WHY+="- \`feat:\` commits: ${feats[*]}. Something new that keeps every existing use working is a minor version."$'\n'
    [ -z "$iface" ] || WHY+="- New since $1: $iface. A new command or flag is a minor version."$'\n'
  else
    LEVEL="patch"
    NEXT="$(bump "$last" patch)"
    if [ "$PRODUCT" = kx ]; then
      WHY+="- No \`feat:\` commit and no new command or flag: fixes, dependency updates, docs and other changes that keep the interface are a patch version."$'\n'
    else
      WHY+="- The Action changed but kx didn't: docs/RELEASING.md releases that as the next patch version, with the same kx ($PINNED_KX)."$'\n'
      [ -z "$iface" ] || WHY+="- New since $1: $iface."$'\n'
    fi
  fi
  if [ "${#COMMITS[@]}" -gt 0 ] && [ -z "$(shipped_changes "$1")" ] && [ "$LEVEL" != kx ]; then
    WHY+="- Nothing users run has changed since $1 (only docs, tests or CI), so this release is optional."$'\n'
  fi
  WHY+="- This is a guess from commit messages and the code. Check it against the table in [docs/RELEASING.md](https://github.com/$REPO/blob/main/docs/RELEASING.md#versions) before tagging."
}

# urgency TAG: sets URGENT (markdown list items, empty when not urgent) and
# VULN_NOTE.
urgency() {
  local c hits=()
  URGENT=""
  VULN_NOTE=""
  for c in "${COMMITS[@]}"; do
    if mentions_security "$(git log -1 --format=%B "$c")"; then hits+=("${c:0:7}"); fi
  done
  [ "${#hits[@]}" -eq 0 ] || URGENT+="- ${hits[*]} mention a security fix (GHSA-, CVE- or \"security\" in the commit message)."$'\n'
  if [ "$PRODUCT" = kx ]; then
    if ! command -v govulncheck >/dev/null; then
      note "govulncheck is not on PATH: not checking the released kx"
      return
    fi
    vulncheck "$1"
    case "$VULN_STATE" in
      found) URGENT+="- govulncheck finds known vulnerabilities in the released kx ${1#v} (linux/amd64): ${VULN_IDS:-see the workflow log}. Check that main fixes them, then release."$'\n' ;;
      error) VULN_NOTE="govulncheck couldn't check the released kx ${1#v}: see the [workflow log]($RUN_URL)." ;;
      clean) VULN_NOTE="govulncheck finds no known vulnerabilities in the released kx ${1#v}." ;;
    esac
  fi
}

# ci_lines: the CI part of the issue, from read_ci.
ci_lines() {
  case "$CI_STATE" in
    passed) echo "CI passed on main's newest commit, ${HEAD:0:7}: [CI run]($CI_URL)." ;;
    not-run)
      echo "**Before tagging, run CI on main.** CI hasn't run on main's newest commit, ${HEAD:0:7} (merges that GitHub Actions makes, such as Dependabot's auto-merges, don't start workflows). The newest CI run on main, on ${CI_SHA:0:7}, passed: [CI run]($CI_URL). Start CI on main and wait for it to pass:"
      echo
      echo '```sh'
      echo "gh workflow run ci.yml --repo $REPO --ref main"
      echo '```'
      ;;
    running) echo "**Don't tag yet:** CI is still running on main (${CI_SHA:0:7}): [CI run]($CI_URL). This issue is updated the next time the reminder runs." ;;
    failed) echo "**Don't tag yet:** CI didn't pass on main (${CI_SHA:0:7}, $CI_CONCLUSION): [CI run]($CI_URL). Fix main first." ;;
    *) echo "**Don't tag yet:** CI hasn't run on main." ;;
  esac
}

# release_commands: how to release NEXT, copied from docs/RELEASING.md.
release_commands() {
  if [ "$PRODUCT" = kx ]; then
    cat <<EOF
As a repository admin, tag main ([release checklist](https://github.com/$REPO/blob/main/docs/RELEASING.md#release-checklist), step 3). \`git log -1\` should show ${HEAD:0:7}, the commit checked above; if main has moved on, make sure CI passed on the new commit first.

\`\`\`sh
git switch main
git pull --ff-only
git log -1 --oneline        # the commit you mean to release
git tag -a v$NEXT -m "kx $NEXT"
git push origin v$NEXT
\`\`\`

Then follow the rest of the checklist: watch the Release workflow, verify the release yourself, and publish the Action with \`scripts/publish-action.sh $NEXT\` in Kubernetix-AI/deploy.
EOF
  else
    local args="--action-version $NEXT ${NEW_KX:-$PINNED_KX}"
    if [ "$NEXT" = "$NEW_KX" ]; then args="$NEXT"; fi
    cat <<EOF
As a repository admin with two-factor authentication and \`gh\` signed in, from a clean, up-to-date \`main\` ([docs/RELEASING.md](https://github.com/$REPO/blob/main/docs/RELEASING.md#releasing), "Releasing"): run the E2E workflow on main and wait for it to pass, then a dry run, which changes nothing, then publish.

\`\`\`sh
gh workflow run e2e.yml --repo $REPO --ref main
git switch main && git pull --ff-only
scripts/publish-action.sh $args
scripts/publish-action.sh --push $args
\`\`\`

That publishes \`v$NEXT\` but doesn't move the major tag. Then (steps 5 to 7): wait for CI to pass on main, run the post-publish smoke and wait for it to pass, and only then move the major tag:

\`\`\`sh
gh workflow run e2e.yml --repo $REPO --ref main -f action-ref=v$NEXT
scripts/publish-action.sh --move-major $NEXT
scripts/publish-action.sh --move-major --push $NEXT
\`\`\`
EOF
  fi
}

# render TAG: writes the issue's title to TITLE and its body to BODY_FILE.
render() {
  local c n=0 subject
  TITLE="Release $PRODUCT $NEXT"
  [ -z "$URGENT" ] || TITLE="URGENT: $TITLE"
  {
    echo "<!-- Written by the Release reminder workflow (.github/workflows/release-reminder.yml). Edits here are overwritten. -->"
    if [ "$READY" != true ]; then
      echo
      echo "**Not ready to release yet: see CI below.**"
    fi
    echo
    echo "**Suggested version: $NEXT.** The newest release is $1."
    if [ -n "$URGENT" ]; then
      echo
      echo "**URGENT: release soon.**"
      echo
      printf '%s' "$URGENT"
    fi
    echo
    echo "Why this version:"
    echo
    echo "$WHY"
    echo
    echo "### CI"
    echo
    ci_lines
    [ -z "$VULN_NOTE" ] || printf '\n%s\n' "$VULN_NOTE"
    echo
    echo "### Waiting to be released"
    echo
    if [ "${#COMMITS[@]}" -eq 0 ]; then
      echo "No commits on main since $1."
    else
      echo "${#COMMITS[@]} commit(s) on main since $1, newest first ([all changes](https://github.com/$REPO/compare/$1...$HEAD)):"
      echo
      for c in "${COMMITS[@]}"; do
        n=$((n + 1))
        if [ "$n" -gt "$MAX_LISTED" ]; then
          echo "- and $((${#COMMITS[@]} - MAX_LISTED)) more"
          break
        fi
        subject="$(git log -1 --format=%s "$c")"
        echo "- $c ${subject//@/@$WJ}"
      done
    fi
    echo
    echo "### How to release $PRODUCT $NEXT"
    echo
    release_commands
    echo
    echo "---"
    echo "<sub>The [Release reminder](https://github.com/$REPO/actions/workflows/release-reminder.yml) workflow opens this issue when something is waiting to be released, updates it every Monday and closes it when nothing is. It never creates tags or releases. Run it by hand from the Actions tab to refresh this issue.</sub>"
  } >"$BODY_FILE"
}

# open_issues: the numbers of the open reminders, oldest first.
open_issues() {
  gh issue list --repo "$REPO" --label "$LABEL" --state open --limit 50 --json number | jq -r '.[].number' | sort -n
}

# run_gh ARGS...: runs gh, or only prints the command with --dry-run.
run_gh() {
  if [ "$DRY_RUN" = true ]; then
    echo "dry run: gh $*"
  else
    gh "$@"
  fi
}

summary() {
  echo "$*"
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then echo "$*" >>"$GITHUB_STEP_SUMMARY"; fi
}

main() {
  DRY_RUN=false
  case "${1:-}" in
    --dry-run) DRY_RUN=true ;;
    "") ;;
    *) die "usage: scripts/release-reminder.sh [--dry-run]" ;;
  esac
  REPO="${GITHUB_REPOSITORY:?set GITHUB_REPOSITORY to owner/name}"
  PRODUCT="${REPO#*/}"
  case "$PRODUCT" in
    kx | deploy) ;;
    *) die "don't know how $REPO is released" ;;
  esac
  RUN_URL="https://github.com/$REPO/actions/runs/${GITHUB_RUN_ID:-}"
  git rev-parse -q --verify "$MAIN^{commit}" >/dev/null || die "no origin/main here: run it in a clone of $REPO with main fetched"
  HEAD="$(git rev-parse "$MAIN")"

  local tag issues=() keep
  tag="$(latest_release_tag)"
  [ -n "$tag" ] || die "no release tag (vX.Y.Z) yet"
  mapfile -t COMMITS < <(git log --format=%H "$tag..$MAIN")
  mapfile -t issues < <(open_issues)

  NEW_KX=""
  PINNED_KX=""
  if [ "$PRODUCT" = deploy ]; then
    local kx
    PINNED_KX="$(pinned_kx)"
    [ -n "$PINNED_KX" ] || die "can't find the pinned kx version in action.yml"
    kx="$(latest_kx)"
    if [ -n "$kx" ] && version_gt "$kx" "$PINNED_KX"; then NEW_KX="$kx"; fi
  fi

  if [ "${#COMMITS[@]}" -eq 0 ] && [ -z "$NEW_KX" ]; then
    summary "Nothing is waiting to be released: $tag is up to date with main."
    for keep in "${issues[@]}"; do
      run_gh issue close "$keep" --repo "$REPO" --reason completed \
        --comment "Nothing is waiting to be released any more: $tag is up to date with main."
    done
    return 0
  fi

  read_ci "$HEAD"
  suggest "$tag"
  urgency "$tag"
  BODY_FILE="$(mktemp)"
  render "$tag"

  if [ "${#issues[@]}" -gt 0 ]; then
    keep="${issues[0]}"
    run_gh issue edit "$keep" --repo "$REPO" --title "$TITLE" --body-file "$BODY_FILE"
    summary "Updated #$keep: $TITLE (CI: $CI_STATE)."
    local dup
    for dup in "${issues[@]:1}"; do
      run_gh issue close "$dup" --repo "$REPO" --reason "not planned" --comment "Duplicate of #$keep."
    done
  elif [ "$READY" = true ]; then
    if [ "$DRY_RUN" != true ] && ! gh api "repos/$REPO/labels/$LABEL" >/dev/null 2>&1; then
      gh label create "$LABEL" --repo "$REPO" --color 0E8A16 \
        --description "Opened by the Release reminder workflow: something is waiting to be released"
    fi
    run_gh issue create --repo "$REPO" --title "$TITLE" --body-file "$BODY_FILE" --label "$LABEL"
    summary "Opened: $TITLE."
  else
    summary "Not opening a reminder for $PRODUCT $NEXT: CI on main is $CI_STATE (${CI_URL:-no run})."
    echo "::warning::Something is waiting to be released, but CI on main is $CI_STATE: no reminder opened."
  fi
  if [ "$DRY_RUN" = true ]; then
    printf '\n--- %s\n' "$TITLE"
    cat "$BODY_FILE"
  fi
  rm -f "$BODY_FILE"
}

# Tests source this file to call its functions.
if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  main "$@"
fi
