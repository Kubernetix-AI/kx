# Releasing kx

kx is released by pushing a tag. The [release workflow](../.github/workflows/release.yml) checks
the tagged commit against the real Kubernetix, builds the binaries on GitHub, attests them,
publishes them and checks what it published. Nothing is built or uploaded from a laptop, and
nothing is published unless [the e2e gate](#the-e2e-gate) passes.

## Versions

kx follows [semantic versioning](https://semver.org). Its public interface is:

- command names, flags and arguments;
- exit codes and the two-line error format;
- the keys of every `--json` output, and the rule that a command's result (for `kx deploy`,
  the URL) is the only thing on standard output;
- environment variables (`KX_TOKEN`, `KX_ORG`, `KX_APP`, `KX_API_URL`), `.kx.json` and the
  settings file;
- the release file names below, which the install scripts and the
  [Kubernetix-AI/deploy](https://github.com/Kubernetix-AI/deploy) Action download.

| Change | Version |
|---|---|
| A fix that keeps the interface | patch: 1.0.0 → 1.0.1 |
| Something new that keeps every existing use working (a command, a flag, a `--json` key) | minor: 1.0.1 → 1.1.0 |
| Anything that can break a script or workflow that works today | major: 1.1.0 → 2.0.0 |

Wording of human-readable messages may change in any release; scripts should use `--json` and
exit codes.

### Release files

Every release has exactly these seven files. Their names never contain the version and never
change:

```text
kx_linux_amd64.tar.gz    kx_darwin_amd64.tar.gz    kx_windows_amd64.zip
kx_linux_arm64.tar.gz    kx_darwin_arm64.tar.gz    kx_windows_arm64.zip
checksums.txt            (sha256sum format)
```

Each archive holds only `kx` (`kx.exe` on Windows) at its root. A release's files are at
`https://github.com/Kubernetix-AI/kx/releases/download/v<version>/<file>`.
`scripts/check-release-assets.sh` checks a folder of release files against this list, and runs
in CI on every pull request (job "Release dry run") and twice during a release.

## Before the first release

Do these once, right after the `kx` and `deploy` repositories are made public, and before the
first tag:

1. **Require two-factor authentication** for the Kubernetix-AI organization (Organization
   settings → Authentication security).
2. **Apply the rulesets** to both repositories, as a repository admin: a dry run first, then
   `--apply` (see [Protecting tags](#protecting-tags)).

   ```sh
   scripts/apply-rulesets.sh
   scripts/apply-rulesets.sh --apply
   scripts/apply-rulesets.sh --repo Kubernetix-AI/deploy --dir ../deploy/.github/rulesets --apply
   ```

3. **Turn on immutable releases** for this repository (Settings → General → Releases →
   release immutability). Once a release is published, its files and tag can't be changed,
   so nobody with write access can swap the files behind checksums the Action has committed.
   The release workflow is already built for it: everything is uploaded to the draft and
   attested before the release is published.
4. **Turn on private vulnerability reporting** in both repositories (Settings → Code security →
   Private vulnerability reporting). `SECURITY.md` and the Action's error messages link to it.
5. **Rehearse with a release candidate:** tag `v1.0.0-rc.1` and follow the checklist below,
   including publishing the Action for it. Candidates never become "latest" and don't move the
   Action's `v1`.

## Before releasing 1.2

kx 1.2 relies on parts of the Kubernetix API that must be live in production first. Check each
before tagging `v1.2.0` (a release candidate can go out before):

1. **Logins.** The dashboard's token page honours `expires=1d` (and `30d`) from `kx login`,
   and offers the Configure permission on the token it makes for kx.
2. **Changing settings.** Tokens can have the `configure` permission; `PATCH
   /api/v1/apps/{id}/env` takes `{"set"}` and `{"unset"}`; a token's `PUT /api/v1/apps/{id}`
   takes `{"replicas": n}`; `POST /api/v1/apps/{id}/deployments` with an empty body deploys
   the app as configured; app and deployment responses hide variable values from tokens and
   list the names.
3. **A real run** on a test organization, with a token from `kx login`:
   - `kx env set`, `kx env unset` and `kx scale`, with and without `--no-deploy`;
   - a value that makes the app crash on start: kx must say "Kubernetix put <app> back to vN,
     so this change was undone.", naming the version that serves again (not the version
     Kubernetix records the put-back as), and `kx env` must no longer list a name it added;
     `kx status` then shows the record as "vM (vN put back after vK failed)";
   - a variable the app already holds that breaks a rule (over 32768 bytes, set in the
     dashboard): `kx env set` names it, saves nothing, and `kx env unset NAME` clears the way;
   - a token without Configure: kx stops before changing anything, with the fix for a login.

## Before releasing 1.4

kx 1.4 adds `kx import`, which needs Kubernetix's importer in production. Check each before
tagging `v1.4.0` (a release candidate can go out before):

1. **The importer and the hand-off are live** in production: `GET /api/v1/apps/import/config`,
   `POST /api/v1/apps/import/preview` and import-aware `POST /api/v1/orgs/{org}/secrets` and
   `POST /api/v1/apps` (Kubernetix PR 2); the preview's `handoff` field, `handoff_minutes` in
   `config` and the dashboard's `/apps/new?source=yaml&handoff=` landing (Kubernetix PR 7). Until
   `config` answers `handoff_minutes`, `kx import --open` stops before uploading anything (exit 4).
2. **The switch is on for customers** (`YAML_IMPORT=on`), with the privacy policy that covers
   the kept copy (Privacy v5) live first. kx prints the notice on every run; the number of days
   comes from `config`.
3. **Token secrets** (`YAML_IMPORT_TOKEN_SECRETS=on`). kx needs no change either way: the
   preview's rows say what the token may do.
4. **A real run** on a test organization:
   - `kx import FILE --dry-run` and `--json`, then `--yes`: the file's secrets are saved, the app
     is created and deployed, with an Admin's organization token;
   - the same with a Developer's token: the file's secrets need an admin (`Only an admin can
     save secrets.`), and `--leave-empty` deploys without them;
   - `kx import FILE --open` on a terminal lands on the dashboard's Review step with the app;
   - in CI: a missing input exits 2, `--yes` with a deploy token for one app exits 3, and no
     value from the file is printed.
5. **The e2e gate** passes with kx import's checks: `e2e-gi42` must be on `YAML_IMPORT_ORGS`
   (or the switch on for everyone), or `import-dry-run` fails with exit 4.

Then the normal checklist below.

## Release reminder and Dependabot

Every Monday the [Release reminder](../.github/workflows/release-reminder.yml) workflow opens an
issue labelled `release-reminder`, "Release kx 1.2.3", when there are commits on `main` since
the newest release and CI passed on `main`. It suggests a version from the table above, lists
the commits and shows the tagging commands from the checklist below. It updates the issue while
it is open and closes it once nothing is waiting. "URGENT:" in the title means a commit since
the release mentions a security fix (GHSA-, CVE-, "security"), or govulncheck finds a known
vulnerability in the released kx. The workflow never tags or releases anything, and its
version is a guess: check it against the table.

Dependabot's patch and minor updates are merged automatically once CI passes
([dependabot-auto-merge.yml](../.github/workflows/dependabot-auto-merge.yml)); major updates
wait for a person. GitHub doesn't start workflows for a merge that GitHub Actions makes, so
after one, CI hasn't run on `main`'s newest commit. Run it before tagging (the reminder says
when):

```sh
gh workflow run ci.yml --repo Kubernetix-AI/kx --ref main
```

## The e2e gate

The [E2E workflow](../.github/workflows/e2e.yml) builds kx from the commit under test and runs
[`scripts/e2e.sh`](../scripts/e2e.sh) against the real Kubernetix
(`https://platform.kubernetix.ai`). It runs by itself on pull requests from this repository's
own branches that aren't drafts (when opened, reopened, pushed to or marked ready for review),
and in the release workflow, on the tagged commit, before anything is built. It doesn't run on
pushes to `main`: the release checks the commit it releases, and deploys are counted (below).
To run it by hand: `gh workflow run e2e.yml --repo Kubernetix-AI/kx --ref <branch>` (add
`-f ref=<branch, tag or commit>` to check the kx built from another ref with these checks).

It uses the app `kx-ci-e2e` in the organization `e2e-gi42`, which already exists (API tokens
can't create or delete apps, so the e2e never does), and checks, with exit codes and output:

- `kx version`, and `kx whoami` with the token (see [The e2e tokens](#the-e2e-tokens));
- a mistyped command exits 2 and suggests the right one; `kx env API_KEY=s3cr3t` exits 2 and
  never prints `s3cr3t`, also with `--json`;
- `kx deploy` in CI in a folder without a Dockerfile exits 2 without asking, and, on a terminal
  outside CI (a pseudo-terminal), offers to write one for a static `index.html`, writes it and
  deploys it (kx writes a Dockerfile only where a person sees it: there is no option for CI).
  A kx that can't write one deploys `--image` of the image the test sites are built on
  (`nginx/nginx-unprivileged`) instead, so even a new app has an earlier image for `kx rollback`;
- `kx deploy --json` of a small Dockerfile in a git repository tagged `v0.0.0-e2e.<run>`: the
  image is pushed by digest, also under the version tag `0.0.0-e2e.<run>`, to the repository
  `--repository kx-ci-e2e-repository`, and the app's URL serves it;
- `kx env set` deploys (the value is never printed; `kx env list` names the variable and hides
  values), then `kx env unset --no-deploy` only saves; `kx scale 2` deploys that (standard
  output is only the URL) and `kx scale 1 --no-deploy` only saves;
- `kx rollback --yes` puts the earlier site back as a new version (with the saved 1 replica;
  if Kubernetix kept 2, the last step scales back); `kx status --json` shows it, and `kx logs`
  shows a request the run sent to the app.

Each check prints a `PASS`, `FAIL` or `SKIP` line saying what happened, and the job summary
has the table. kx runs as "any other CI" (`CI=true`), so pull request runs deploy too: on
GitHub Actions, kx skips pull request runs on purpose. The checks for what kx 1.2 added (`kx
env`, `kx scale`, version tags, `--repository`, writing a Dockerfile) are skipped with a notice
for a kx older than 1.2, and fail for a kx 1.2 or newer that lacks them. Whatever happened, the
last step leaves the app live, with one replica and without the e2e variable; it deploys only
when a run stopped half-way.

- **One run at a time.** This repository's e2e runs share the app, so they wait for each other
  (concurrency group `kx-e2e-platform`). GitHub keeps only one run waiting and cancels an older
  waiting one: re-run a run (or a release's e2e job) that shows as cancelled. The Action's e2e
  in Kubernetix-AI/deploy deploys an app of its own, `kx-ci-e2e-action`.
- **Deploys per day.** Both apps are in `e2e-gi42`, whose plan allows 50 deploys a day. A kx
  run deploys 5 times (the written Dockerfile, the build, `kx env set`, `kx scale 2`,
  `kx rollback`), or 3 times with a kx older than 1.2, and an Action e2e twice. Before
  deploying, the run checks `kx status` for the deploys left today and fails at once, saying
  so, when too few are left; at the end it prints the deploys it made and how many are left.
- **Forks and Dependabot.** Pull requests from forks and from Dependabot skip the e2e job:
  neither gets Actions secrets. The next release checks what they changed.
- **Too many requests.** A token may send 100 requests a minute, and a run's commands, one
  straight after another, can use them up. When kx stops with "too many requests" (exit 5),
  the run prints a `WARN` line, waits 20 seconds and runs that command again, up to 3 times
  in all (`KX_E2E_RATE_SECONDS`, `KX_E2E_RATE_TRIES`). Kubernetix refuses such a request
  before doing anything, so nothing is done twice.
- **When it fails**, the FAIL line says which check and why. If Kubernetix itself was down,
  re-run the failed jobs once it's back. If kx is wrong, fix it on `main`. In a release, a
  failed e2e stops the release before anything is built: re-run the failed jobs, or tag the
  next patch once the fix is on `main`.

### The e2e tokens

Each repository has its own e2e app and token, all in the organization `e2e-gi42`:

| Repository | Variables | Secret `KX_E2E_TOKEN` |
|---|---|---|
| Kubernetix-AI/kx | `KX_E2E_APP=kx-ci-e2e`, `KX_E2E_ORG=e2e-gi42` | an API token limited to `kx-ci-e2e`, with Deploy, Read, Push images and Configure; it expires on 27 February 2027 |
| Kubernetix-AI/deploy | `KX_E2E_APP=kx-ci-e2e-action`, `KX_E2E_ORG=e2e-gi42` | an API token limited to `kx-ci-e2e-action`, with at least Deploy, Read and Push images; it expires on 1 March 2027 |

Each e2e run shows its token's end date. From 14 days before, it adds a warning, "KX_TOKEN
expires on ..."; once the token has expired, kx's runs fail, releases included, and so do the
Action's. Only a person can make a token (API tokens can't), so CI never rotates one. To rotate
a repository's token, someone who can manage `e2e-gi42`'s tokens:

1. In the dashboard, opens **Settings → API tokens**, creates a token limited to that
   repository's app, with the permissions in the table, and copies it.
2. Saves it in that repository, pasting it at the prompt so it never reaches the command line or
   the shell history:

   ```sh
   gh secret set KX_E2E_TOKEN --repo Kubernetix-AI/kx       # or Kubernetix-AI/deploy
   ```

3. Runs the repository's E2E workflow, and checks the new end date in its log:

   ```sh
   gh workflow run e2e.yml --repo Kubernetix-AI/kx --ref main
   ```

4. Revokes the old token in the dashboard, and updates the table above.

## Release checklist

1. **CI is green on `main`.** The commit you release must be on `main` and its "CI" check must
   have passed. The release workflow refuses a tag that points anywhere else. It runs the e2e on
   the tagged commit; to know before tagging, run it on `main` by hand
   (`gh workflow run e2e.yml --repo Kubernetix-AI/kx --ref main`).
2. **Choose the version** using the table above. The version comes only from the tag; there is
   no version to edit in the code.
3. **Tag `main`** with an annotated tag (the workflow refuses lightweight tags):

   ```sh
   git switch main
   git pull --ff-only
   git log -1 --oneline        # the commit you mean to release
   git tag -a v1.2.3 -m "kx 1.2.3"
   git push origin v1.2.3
   ```

   Only repository admins can push `v*` tags (see [Protecting tags](#protecting-tags)). Push
   one release tag at a time and wait for its run: GitHub keeps only one release run waiting
   behind the running one, so a third tag pushed meanwhile cancels the waiting run. Re-run any
   release run that shows as cancelled.
4. **Watch the Release workflow** in the Actions tab. It runs four jobs:
   - *Check the tag and run the tests*: the tag is `vX.Y.Z` or `vX.Y.Z-rc.N`, annotated and on
     `main`; `go mod verify`, `go vet` and `go test -race` pass.
   - *Check kx against Kubernetix*: [the e2e gate](#the-e2e-gate), with kx built from the tagged
     commit. Nothing is built or published unless it passes. If it shows as cancelled (another
     e2e run started waiting), re-run it.
   - *Build, attest and publish*: goreleaser builds the six archives and `checksums.txt`
     reproducibly and uploads them to a draft release; the files are checked against the
     contract; every file gets a build provenance attestation; then the draft is published.
     The release is never public before its files are attested.
   - *Verify the published release*: downloads the files from the public URLs, checks
     `sha256sum -c`, the archive contents and `kx version`, verifies every attestation, and for
     a stable release checks that `releases/latest` now leads to it. Then it installs kx with
     `curl -fsSL https://platform.kubernetix.ai/install.sh | sh` in a clean home folder, with
     `KX_VERSION` set to the release and, for a stable release, also without it (trying for up
     to 3 minutes while GitHub's latest release catches up), and checks that `kx version` prints
     the release's version ([`scripts/check-install.sh`](../scripts/check-install.sh)).
5. **Verify it yourself** on your own computer:

   ```sh
   mkdir /tmp/kx-1.2.3 && cd /tmp/kx-1.2.3
   gh release download v1.2.3 --repo Kubernetix-AI/kx
   sha256sum -c checksums.txt          # macOS: shasum -a 256 -c checksums.txt
   for f in kx_* checksums.txt; do
     gh attestation verify "$f" --repo Kubernetix-AI/kx \
       --signer-workflow Kubernetix-AI/kx/.github/workflows/release.yml \
       --source-ref refs/tags/v1.2.3 --deny-self-hosted-runners
   done
   curl -fsSL https://platform.kubernetix.ai/install.sh | sh && kx version
   ```

6. **Publish the Action.** In a clone of `Kubernetix-AI/deploy`, run
   `scripts/publish-action.sh 1.2.3` and read its dry run, then run it again with `--push`. It
   commits the release's checksums to the Action, makes the Action use this kx by default and
   tags the Action `v1.2.3`, but leaves `v1` where it is. Then run the Action's post-publish
   smoke, and move `v1` only once it passes:

   ```sh
   gh workflow run e2e.yml --repo Kubernetix-AI/deploy --ref main -f action-ref=v1.2.3
   scripts/publish-action.sh --move-major --push 1.2.3    # refuses until the smoke passed
   ```

   See that repository's `docs/RELEASING.md`, "Releasing".

## Release candidates

Tag `v1.0.0-rc.1`, `v1.0.0-rc.2` and so on, from `main`, exactly as above. The workflow marks
them as pre-releases, so they never become "latest": the install scripts only install one when
asked (`KX_VERSION=1.0.0-rc.1`). Publishing the Action for a candidate tags `v1.0.0-rc.1` in the
Action repository without moving its major tag. When a candidate is good, tag the same commit
`v1.0.0`.

## Hotfixes

Fix the problem on `main` with a pull request, then release the next patch version. Releases
are only made from `main`, so a fix for an older minor or major version also ships as the next
patch of the current one. If supporting an older line ever becomes necessary, change this
policy and the workflow's "on main" check together.

The workflow marks a release "latest" only when it is the highest stable version, so tagging
an older line could never take over what the install scripts download.

## Protecting tags

A `v*` tag is what customers' installers and workflows trust, so:

- **Rulesets** (as code in `.github/rulesets/`): only repository admins may create, update or
  delete `v*` tags; `main` needs a pull request with the "CI" check passing (reported by GitHub
  Actions, so no other app can fake it), and can't be force-pushed or deleted. Apply them with
  `scripts/apply-rulesets.sh` (a dry run) and then `scripts/apply-rulesets.sh --apply`, as a
  repository admin, once the repository is public. GitHub's free plan only enforces rulesets
  on public repositories. Run the script again after changing a JSON file; it updates the
  rulesets in place. The same script protects the Action's tags:
  `scripts/apply-rulesets.sh --repo Kubernetix-AI/deploy --dir ../deploy/.github/rulesets`.
- **Two-factor authentication** is required for every member of the Kubernetix-AI
  organization (Organization settings → Authentication security), so a stolen password alone
  can't push a tag. `apply-rulesets.sh` warns when it isn't on.
- **The workflow** refuses tags that aren't semantic versions, aren't annotated, or point at a
  commit that isn't on `main`, and it builds without any cache that another workflow could
  have written.
- **Immutable releases** (a repository setting) stop anyone from changing a published
  release's files or tag.
- **Attestations** let anyone check that a file was built by this repository's release
  workflow from a given tag, and the Action only installs kx versions whose checksums are
  committed in its own repository.

## Rollback

Never move, delete or reuse a published tag: people and workflows have already pinned it, and
checksums committed in the Action refer to its files.

If a release is bad, work in this order, so that nobody is left with a broken deploy:

1. **Stop the Action using it.** By the time a bad kx is noticed, the Action usually pins it
   and its `v1` points there. In the `deploy` repository, either move `v1` back to the previous
   good Action release (its `docs/RELEASING.md`, "Moving the major tag"), or publish the
   previous good kx under a new Action version:
   `scripts/publish-action.sh --push --action-version 1.2.4 1.2.2`, run its post-publish smoke
   and move `v1` to it with `scripts/publish-action.sh --move-major --push 1.2.4`. Workflows on
   `@v1` use it from their next run.
2. **Stop the install scripts installing it.** Mark the previous good release as "latest", and
   say in the bad release's notes that it is withdrawn and which version to use instead:

   ```sh
   gh release edit v1.2.2 --repo Kubernetix-AI/kx --latest
   gh release edit v1.2.3 --repo Kubernetix-AI/kx --notes "Withdrawn: use kx 1.2.2 or later. <why>"
   ```

   The release and its files stay, so Action releases that pin 1.2.3, and workflows pinned to
   them, keep working.
3. **Fix the problem on `main` and release the next patch version**, then publish the Action
   with it.

**Removing a release's files** is only for a build that is itself harmful (for example a
compromised build). It breaks every Action release that pins that kx: their workflows stop with
"kx 1.2.3 is no longer available". So first do step 1, and withdraw the version from the
Action (its `docs/RELEASING.md`, "Withdrawing a kx version"). Then delete the GitHub release,
keeping the tag: `gh release delete v1.2.3 --repo Kubernetix-AI/kx` (without `--cleanup-tag`).
With immutable releases on, GitHub doesn't let you change a published release's files; check
GitHub's documentation on immutable releases for how to remove one, or ask GitHub Support.

If the workflow fails before publishing, the draft release stays hidden. Fix the cause and
re-run the failed jobs; goreleaser replaces the old draft. If the *Verify the published release*
job fails, re-run it once first, because a download or the `releases/latest` redirect can lag
just after publishing. If it fails again, treat the release as bad and follow the steps above.

## Reproducing a release

The build is reproducible: the archives depend only on the commit, the Go toolchain (pinned
by the `toolchain` line in `go.mod`) and the goreleaser version (pinned in the release
workflow), not on the time or the machine. To rebuild a release and compare it with the
published `checksums.txt`:

```sh
go install github.com/goreleaser/goreleaser/v2@v2.20.1   # the version in release.yml
git checkout v1.2.3
goreleaser release --clean --skip=publish
diff dist/checksums.txt <(curl -fsSL https://github.com/Kubernetix-AI/kx/releases/download/v1.2.3/checksums.txt)
```
