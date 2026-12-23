# kx import: implementation notes (YAML import, row K)

`kx import` is row K of Kubernetix's YAML import plan
(`docs/plans/2026-12-18-yaml-import/` in the Kubernetix repository: architecture.md §3.6,
§10 row K; ux.md's kx parts). The request and response shapes, codes and token rules come
from Kubernetix PR 2 (branch `claude/yaml-import-api`, head `487235861`): its handlers and
tests, not only the plan. This file records where the code is, what it decides that the plan
leaves open, and where it differs from the plan.

## Where things are

| Path | What |
|---|---|
| `cmd/import.go` | The command: flags, local checks, the `config` handshake, the notice, the preview, the chooser, inputs and prompts, the table and `--json`, `--open`, creating the secrets and the app, and the deploy (through `internal/deploy`). |
| `cmd/import_copy.go` | kx's words for every row code, `read.*` result and offer trigger of PR 2's catalogue, and the fallbacks for codes a newer Kubernetix adds. |
| `internal/importfile` | The file checks kx makes before uploading (size, archive, encoding), a `gopkg.in/yaml.v3` reader for the file's Secret values and plain environment values, and the keyed check. Fuzz tests `FuzzCheck` and `FuzzRead` (`make fuzz`). |
| `internal/api/import.go` | `ImportConfig`, `PreviewImport`, `CreateSecret` (never retried) and `CreateAppFrom` (the server's proposal as the body). |
| `internal/version/compare.go` | `Parse` and `Compare`, moved from `internal/deploy/version.go` (§3.6.2) and used by both. |
| `internal/deploy` | `Options.Create`: `kx import` creates the secrets and the app in place of kx's own `POST /apps`, after every check, then deploys as `kx deploy` does. |
| `cmd/session.go` | `newAppSession`: `KX_APP` and the folder's `.kx.json` app don't apply to `kx import`. |
| `internal/api/explain.go`, `internal/kxerr` | `import_not_available` (exit 4) and `token_not_allowed` for an app's token creating an app (exit 3); the new codes are in `allCodes`. |
| `cmd/testdata/yaml-import/codes.generated.json` | A byte copy of PR 2's `frontend/src/lib/yamlImport/codes.generated.json` (last changed in PR 2 commit `82977cfe5`), for `TestImportCopy_EveryCode`. |
| `internal/importfile/testdata/hmac_vector.json` | A byte copy of PR 2's `control-plane/platform-api/src/testdata/yaml-import/hmac_vector.json` (added in `82977cfe5`): the HMAC vector shared with platform-api and the dashboard's tests. |
| `cmd/import_fake_test.go`, `cmd/import_test.go` | The fake importer (PR 2's contract: every response code and refusal), golden, exit-code, canary, version and catalogue tests. |
| `scripts/e2e.sh` | `check_import` (kx 1.4 or later), with the e2e app's token. |

## Decisions the plan leaves open

1. **The file is uploaded as it is.** The preview's `text` is the file kx read (its UTF-8 BOM
   dropped), Secret values included: Kubernetix reads them there to make the keyed `check`
   kx verifies (D21), and keeps only a copy with values removed. kx adds nothing to the file.
   Values kx holds itself (from `--secret`, a prompt, or the file's Secrets once read) go only
   into `POST /orgs/{org}/secrets`; environment values go only into `POST /apps`.
   `TestImport_Canaries` checks every request body, stdout, stderr (other than `::add-mask::`),
   `--json`, the config directory, the folder and `TMPDIR`.
2. **Environment values come from kx's own reading.** PR 2 hides environment values from tokens
   (`env_vars` values `""` and `env_vars_hidden: true`). kx fills them from its own parse of the
   file, resolved as the server does (envFrom first, the last ConfigMap of a name wins, a later
   `env` entry replaces an earlier one). There is no check for these (they are not secrets, and
   PR 2 gives none); a name kx can't resolve becomes kx's own `env.unreadable` row, which needs
   input. kx never sends `env_vars_hidden` back.
3. **`--yes` never asks.** With `--yes`, kx asks nothing, even on a terminal: several apps
   without `--app` exit 2 (`import_choose_app`), and a missing input exits 2
   (`import_input_needed`).
4. **Without `--yes` and without a terminal** (CI, or `-`): a missing input exits 2
   (`import_input_needed`, as the e2e step of §3.6.11 expects); otherwise kx shows the table,
   says "Nothing was created. To create and deploy it, run again with --yes." and exits 0. An
   app's token says why it can't create, and exits 0. `--dry-run` exits 0 once the table is
   shown (a file with several apps and no `--app` still exits 2 without a terminal).
5. **Read failures.** `read.helm` and `read.compose` exit 2 as `import_nothing_to_import`, after
   the offer; every other `read.*` exits 2 as `import_unreadable`, with kx's reason and the
   line. A file kx can't read itself (an archive, UTF-16, not UTF-8, over `max_bytes`) is never
   uploaded.
6. **Masking.** In GitHub Actions kx masks the secret values it is about to save, right before
   saving them. It doesn't mask environment values: they aren't secrets, and the dashboard
   shows them.
7. **`--set`.** `command` and `args` split on spaces (`strings.Fields`); `--leave-empty command`
   (or `args`) drops it from the app. `--secret NAME` matches a secret's `save_as`, then its
   `env_var`. A `--secret` or `--leave-empty` that matches nothing is a usage error (exit 2),
   so a typo never deploys an app without a secret. kx never echoes a `--set` value.
8. **The name is taken at create time** (`duplicate_app`): exit 2 with "Run kx import again, and
   Kubernetix proposes another name; or choose one with --set name=NAME."
9. **Help.** `import` is listed under "More commands:" (after `apps`), so `kx --help`'s first
   screen stays the deploy path.
10. **Each run** makes a new `import_id` (UUID v4) and `check_key` (32 random bytes); each
    preview request has its own idempotency key, kept across its retries (503 `import_busy` is
    retried, and so is 429 when Kubernetix asks for a wait of 10 seconds or less, as for
    every request).

## Differences from the plan

1. **`--open` waits for PR 7.** kx sends `handoff: {candidate}` only when `config` answers
   `handoff_minutes` (PR 2 doesn't): until then `kx import --open` stops before uploading
   anything, exit 4 (`import_not_available`, "Kubernetix can't open an import in the dashboard
   yet, so nothing was uploaded."). A preview without a `handoff_id` exits 4 too ("Kubernetix
   read the file but didn't keep it for the dashboard"). The "finish in the browser" fix for a
   token that can't save secrets appears only when `handoff_minutes` is set. What kx needs
   from PR 7:
   - `GET /apps/import/config` answers `handoff_minutes` (a whole number above 0); kx prints it
     in the D25 line and in "The link works once, for you, for N minutes.";
   - `POST /apps/import/preview` takes `"handoff": {"candidate": "<workload name>"}` with the
     same `import_id` as an earlier preview of the run, and answers `handoff_id` matching
     `^[A-Za-z0-9_-]{16,64}$` (PR 7's 22-character base64url fits); none when the workload
     isn't importable;
   - the hand-off is single-use, for the token's creator, for `handoff_minutes`;
   - the dashboard opens `<dashboard>/apps/new?source=yaml&handoff=<id>` on Review, with the
     D25 line (the same words kx prints);
   - two importable workloads with the same name (different kinds or namespaces) can't be told
     apart by `candidate`: PR 7 takes the first; kx names the one the person chose.
2. **Version.** The plan's §3.6.12 moves `## Unreleased` into `## 1.3.0`: done, as `## 1.4.0` since kx mcp shipped as 1.3.0, with the
   release itself waiting for D20 (`YAML_IMPORT=on`).
3. **A new dependency**, `gopkg.in/yaml.v3` v3.0.1 (MIT and Apache-2.0, in
   `THIRD_PARTY_NOTICES.md`). It was not in `go.mod` before. `go.sum` also gains the module
   hash of `gopkg.in/check.v1` (its `go.mod` line was there already), which `go mod tidy`
   wants because yaml.v3's tests import it; no code from it is built into kx. CONTRIBUTING asks for an issue before a new dependency: the owner agreed (O11), and
   the issue still needs opening.
4. **The e2e checks** run with the e2e app's token, so they never create an app: `--dry-run`
   rows, `--json` keys, a missing input in CI exits 2 with no canary printed, and `--yes`
   exits 3. They need PR 2 in production and `e2e-gi42` on `YAML_IMPORT_ORGS`; until then
   `import-dry-run` fails with exit 4 for a kx 1.4. The creating paths are checked by hand
   before tagging (`docs/RELEASING.md`, "Before releasing 1.4").

## Tests

```sh
go test -race ./...                       # unit and command tests (fake API, no network)
go test ./cmd -run 'Import' -v            # kx import's command tests
make fuzz FUZZTIME=30s                    # includes FuzzCheck and FuzzRead
```

`FuzzRead` runs with `-fuzzminimizetime 100x`: its inputs are seven strings, and the default
minimization (60 s for each new interesting input) left it running for about 3 s of every
30. With it, 30 s of `FuzzRead` runs about 500,000 inputs.

```sh
golangci-lint run ./...
scripts/e2e.test.sh                       # the e2e script's own tests (fake kx)
```
