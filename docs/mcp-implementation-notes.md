# kx mcp: implementation notes (PR 1, kx 1.3.0)

These notes go with the approved design, *Architecture: AI Agent Access (kx mcp, OpenAPI spec,
docs page)*, 2026-12-19. They list what was built, where it departs from the design and why,
the tests, the check with a real MCP client, and what this branch shares with `kx import`
(branch `claude/kx-import`). On 2026-12-21 the owner decided that kx mcp ships first, as kx
1.3.0, and kx import follows as 1.4.0.

## What was built

| File | What it holds |
|---|---|
| `internal/mcp/jsonrpc.go` | JSON-RPC 2.0 over newline-delimited stdio: a line reader with a 4 MiB cap, message classification (request, notification, client response), error codes, a writer that sends each message as one line through a redactor. |
| `internal/mcp/server.go` | The server: `initialize` with version negotiation, `ping`, `tools/list`, `tools/call`, one request at a time. The redactor. |
| `internal/mcp/schema.go` | One description per tool argument that builds both the `inputSchema` and the check of `tools/call` arguments, so the two can't disagree. |
| `internal/mcp/tools.go` | The nine tools, their annotations, handlers, and the mapping of errors to `isError` results. |
| `cmd/mcp.go` | `kx mcp`: resolves the login for each tool call and serves on standard input and output. |
| `cmd/root.go`, `cmd/testdata/help.golden`, `cmd/commands_test.go` | `mcp` in `--help`, under "More commands:", after `scale`. |
| `README.md`, `CHANGELOG.md` (1.3.0), `CONTRIBUTING.md` (layout row), `Makefile` (two fuzz targets) | Docs. |
| `scripts/e2e_mcp_test.sh`, `scripts/e2e_mcp_test.test.sh` | The e2e script against the real Kubernetix, and its self-test against a fake kx (see "E2E script"). |

`go.mod` and `go.sum` are unchanged: no new module (`go mod tidy` leaves no diff).

Tools: `list_apps`, `get_app`, `app_status`, `get_logs` and `usage` read; `create_app` (added
after review by owner decision, see "create_app") makes an image app; `deploy`, `rollback` and
`set_env` change an app. None deletes, and there is no generic passthrough. Every tool carries
`readOnlyHint`, `destructiveHint`, `idempotentHint` and `openWorldHint` as the design's table
says (read tools: read-only, idempotent, closed world; `create_app` and `deploy`: open world;
`rollback`: destructive, open world; `set_env`: idempotent, open world), plus an annotation
`title`.

## Protocol versions and the 2026-07-28 revision (final review, CODE-6)

kx mcp speaks 2025-11-25, 2025-06-18, 2025-03-26 and 2024-11-05, all of which open with
`initialize`. A client asking for anything else is offered 2025-11-25.

I may not edit the design document (it lives outside this worktree), so the two statements the
final review asked for are here:

- **(a) A 2026-07-28 dual-era client falls back.** A client that speaks both eras probes
  `server/discover` first; kx mcp answers `-32601` (method not found), and the client falls
  back to `initialize`. Source: modelcontextprotocol.io/specification/2026-07-28/basic/transports/stdio,
  section "Backward Compatibility". This is no longer only on paper: the real-client check
  below saw Claude Code 2.1.351 do exactly this (a `server/discover` probe carrying
  `io.modelcontextprotocol/protocolVersion: 2026-07-28` in `_meta`, then `initialize` with
  2025-11-25 after kx mcp's `-32601`).
- **(b) When to add `server/discover`:** before the first kx release where a target client is
  confirmed to have dropped `initialize`.

Test: `internal/mcp/testdata/server_discover_fallback.golden` (`server/discover` gets `-32601`,
then `initialize` and a tool call work in the same session), and
`TestServer_NegotiatesEverySupportedVersion` (2026-07-28 in `initialize` is offered 2025-11-25).

## Deviations from the design, each with its reason

Protocol layer

1. **Requests before `initialize` get `-32002`** ("server not initialized"). The design says
   "error" without a code. JSON-RPC leaves -32000 to -32099 to servers; -32002 is the Language
   Server Protocol's code for the same case. `ping` is allowed before `initialize` (the MCP
   lifecycle allows it); unknown methods are `-32601` at any time, which (a) relies on.
2. **A second `initialize` gets `-32600`**, and **a JSON-RPC batch gets `-32600`**. The design
   lists only -32700, -32601 and -32602; batches were dropped from MCP in 2025-06-18, and
   answering one with a clear error beats a silent drop.
3. **`id: null` and object ids get `-32600`**; responses the client sends (it never gets a
   request from kx mcp) are ignored like notifications.
4. **Requests are handled one at a time; `notifications/cancelled` is ignored** like every
   notification (as the design says). A slow call delays the next request; each HTTP request
   is bounded by the API client's 30 s timeout. Concurrency and cancellation can come later
   without changing the protocol surface.
5. **The 30 s timeout is per HTTP request** (the `api.Client` default the design names), not
   per tool call: a multi-call tool or a retried request can take longer. A per-call deadline
   could cut a deploy request off mid-flight and leave its outcome unknown.

Arguments (`invalid_arguments`, after the review)

Arguments that don't fit a tool are a tool execution error, `isError: true` with
`{"error": "invalid_arguments", "message", "fix"}`, in every negotiated version, and send no
request. The first version of this branch answered them with JSON-RPC `-32602`, as the design
did; the review asked for a check of the spec, which confirms the change:

- 2025-11-25 changelog: "Clarify that input validation errors should be returned as Tool
  Execution Errors rather than Protocol Errors to enable model self-correction (SEP-1303)."
  (modelcontextprotocol.io/specification/2025-11-25/changelog)
- 2025-11-25 tools page, "Error Handling": protocol errors are "Unknown tools", "Malformed
  requests (requests that fail to satisfy CallToolRequest schema)" and "Server errors"; tool
  execution errors, "Reported in tool results with `isError: true`", include "Input
  validation errors (e.g., date in wrong format, value out of range)". Its example protocol
  error is `-32602` "Unknown tool". (modelcontextprotocol.io/specification/2025-11-25/server/tools)

So `-32602` remains for an unknown tool and for a `tools/call` that doesn't fit
CallToolRequest: no `name`, a `name` that isn't a string, params or `arguments` that aren't an
object (`null` or absent arguments are none). `isError` exists since 2024-11-05, so the older
versions get the same answers, and the goldens show it on 2024-11-05 and 2025-06-18. The
messages are the old ones without "Invalid params: ", and still never repeat an argument's
name or value (6). `set_env`'s two cross-field rules now run as a tool-level check before the
login is read, like the schema's.

6. **Unknown argument names are never repeated**, and an invalid variable name in `set` or
   `unset` isn't either ("kx doesn't show it: it may be a secret"). The message lists the
   arguments the tool takes instead. An agent can put anything in a key, `SECRET=value`
   included; this is kx's rule for the command line (`mayBeSecret`), taken one step further.
7. **A `null` argument counts as not given.** Agents often send `null` for optional
   arguments; refusing them helps nobody.
8. **`get_logs` caps `limit` above 500 at 500** (the design's "caps"); below 1 is `invalid_arguments`.
   `since` takes kx logs' rule (`30m`, `2h`, `2d`, at most 30 days).
9. **`app_id` and `to_deployment_id` must look like ids** (letters, digits, `-`, `_`, at most
   64), so nothing else reaches the request path. `image_url` must have no spaces or control
   characters. `set` names follow `kx env set` (letters, digits, `_`); `unset` names follow
   Kubernetix's wider rule, so a variable set in the dashboard can be removed. A name in both
   `set` and `unset` is `invalid_arguments`; so is `set_env` with neither.

Tool behaviour

10. **`list_apps` with a token for one app** (a deploy token) gets 403 from `GET /apps`; it then
    asks `whoami` and returns that one app, with a `note`, as `kx apps list` does. The design
    marks `list_apps` "org only"; without this an app token's agent could never find its
    `app_id`.
11. **`rollback` is refused while the newest deployment is still in progress**
    (`previous_deploy_running`). `kx rollback` waits for it instead; an agent should not wait
    minutes inside one tool call, and rolling back across a running deploy races it.
12. **`rollback` sends its POST once, never retried** (`kx rollback`'s rule: Kubernetix doesn't
    deduplicate rollbacks by key). A rollback with no clear answer (502/503/504, timeout,
    network) is `rollback_unconfirmed` with `may_have_started: true`. Without
    `to_deployment_id` it picks the target as `kx rollback` does (newest earlier version that
    went live with a different image); `to_deployment_id` is looked up among the last 100
    deployments, as `kx rollback --to`.
13. **`set_env` save failure says `saved: false`, or `saved: null` with `saved_unknown` when
    the PATCH got no answer.** The design says a failed patch saved nothing, which isn't so for
    a gateway timeout. A deploy after the save that fails says `saved: true`,
    `deployed: false`, the names set and unset, and the deploy's error, as designed; with no
    clear answer it adds `may_have_started: true`. The deploy after a save sends an empty body,
    which deploys the app as configured, as `kx env set` does.
14. **`deploy` with no clear answer adds `may_have_started: true`** and a fix that says to
    check with `app_status` first. The request itself is retried with the same idempotency key
    on 502/503/504, as `kx deploy`.
15. **Error content carries `fix` and `status` too** (the design names code and message). The
    code, sentence and fix are `api.Explain`'s, so the agent reads what a person would; fixes
    that point at kx commands (`kx status`, `kx apps list`, `kx link`) point at the tools
    instead (`app_status`, `list_apps`). `app_not_found` reads "There's no app with that id."
    (the design's "No app with that ID"). Errors never name `KX_APP` or the folder's app: the
    tool's client forgets it.
16. **Outputs are the API's objects, with three changes:** env var values are hidden whatever
    the API sends (forced to `""` with `env_vars_hidden: true`, the API's own shape); a
    deployment's `error_message` (the platform's internal text, which kx never prints either)
    is dropped and its class put in `error_code`; and some tools wrap the object:
    `list_apps` → `{apps, count, note?}`, `get_logs` → `{app_id, since, limit, count, lines}`
    (each line `{time, line, pod?}`, control characters removed as `kx logs` does),
    `rollback` → `{deployment, from, to}`, `set_env` → `{saved, set, unset, app | deployment,
    note}`. `app_status`'s `warnings` are objects `{call, error, message}`, with `call`
    `list_deployments` or `list_replicas`.
17. **The login is resolved for each tool call, not at start.** kx mcp starts and answers
    `initialize` and `tools/list` without a login, and each tool then says "You're not logged
    in to Kubernetix. Run: kx login"; a `kx login` made while it runs is picked up. kx mcp
    never logs in by itself, and on a terminal it says on standard error that it's meant for
    an agent.

Secrets

18. **A redactor on every line written**, beyond the design's canary: each token a session
    used, and anything shaped like a whole kx token (`kx_` + 40 or more letters and digits),
    becomes its 11-character prefix and `…`. This covers what kx can't vet, such as the app's
    own log lines printing a token. `set_env` values of 8 characters or more are removed from
    an API error's text in case Kubernetix ever repeats one (shorter values like `on` or `1`
    would garble the message).

Scope

19. **The E2E script exists but no workflow runs it, and it has not run against the real
    API.** `scripts/e2e_mcp_test.sh` is written and tested against a fake kx (see "E2E
    script"), but this task allowed no production calls. Wiring it into `e2e.yml`, the release
    gate (whose `scripts/e2e.sh` kx import rewrote), is the owner's decision; see the end.
20. **`internal/kxerr/kxerr.go` is not changed.** The design lists it as shared with kx import;
    kx mcp's own errors live in `internal/mcp`, so there is no conflict there.
21. **Files:** four source files (`schema.go` added to the design's three) and five test files
    (`fake_test.go`, the fake API and harness, added to the design's four).

## Tests

Run here with `GOFLAGS=-p=2` under `systemd-run --user --scope -p MemoryMax=3G`.

| Package | Top-level tests | Subtests | Result |
|---|---|---|---|
| `internal/mcp` (new) | 32 (incl. the seed runs of 2 fuzz tests) | 88 | pass |
| `cmd` | 278 (6 new: `TestMCP_*`; `TestHelp_FirstScreen_Golden` updated) | 33 | pass |
| every other package | 431 | 349 | pass, unchanged |
| `scripts/e2e_mcp_test.test.sh` (new) | 108 checks | | pass (about 60 s) |

`go test -race ./...`: every package with tests (16) passes (741 top-level tests, 470
subtests, with `create_app`). `FuzzParseMessage` and `FuzzServe` ran 20 s each with no
finding, and `FuzzServe` 20 s again after the review's changes and after `create_app`. `shellcheck -x scripts/*.sh`
(as `ci.yml` runs it) is clean. `gofmt -l .` is empty, `go vet ./...` and `golangci-lint run ./...` (v2.15.0,
the repo's config) report nothing, `go mod tidy` leaves no diff.

What `internal/mcp` covers:

- **Golden JSON-RPC transcripts** (`testdata/*.golden`, interleaved `-->` / `<--`):
  `negotiate_newest` (2025-11-25 → 2025-11-25), `negotiate_older` (2024-11-05 → 2024-11-05),
  `negotiate_unknown` (2099-01-01 → 2025-11-25), `protocol_errors` (requests before
  `initialize`, `ping` before it, bad `initialize`, `notifications/initialized`, cancelled and
  unknown notifications with no answer, a client response ignored, unknown method, malformed
  JSON, batch, null id, wrong `jsonrpc`, second `initialize`, unknown tool, arguments that are
  an array, all `-32602` or other JSON-RPC errors; missing, unknown and mistyped arguments as
  `invalid_arguments` results), `negotiate_older` (also an `invalid_arguments` result on
  2024-11-05), `server_discover_fallback`; and `tools_list.golden` (all nine tools, schemas
  and annotations).
- **Every supported version** echoed; 2026-07-28, 2099-01-01 and "" get 2025-11-25. In each
  supported version, bad arguments are an `isError` result and an unknown tool is `-32602`.
- **create_app** (`TestTools_CreateApp`): name taken (409), the plan's app limit (402
  `max_apps`), a token for one app and one without Deploy (403), an unanswered create (one
  `POST /apps`, `may_have_created`), created but the deploy refused (402 deploys a day) and
  unanswered (retried with one key, `may_have_started`); in every case exactly one create, and
  neither the name nor the image repeated. Happy paths check the create body (`source_type:
  image`, port 8080 or the one given) and the deploy body and key; 13 more argument cases.
  The secret canary has a successful `create_app` and a refused one whose error repeats the
  token.
- **Tools:** each tool's happy path with the exact requests sent; 27 `invalid_arguments` cases
  (the old 28 invalid-params cases less the array, which is now a malformed call), each an
  `isError` result with the exact message and fix, sending no request; 7 malformed calls and
  unknown tools as `-32602`; absent and `null` arguments as none; API errors as `isError`
  results (403 with token prefix and name, 429 with and without `Retry-After`, 401 expired and
  revoked, 404, 500 after retries, 502 on deploy, a refused image with its field and hint); deploy retried with one idempotency key; `get_logs`
  oldest first across two replicas' streams, control characters removed, the 500 cap;
  `app_status` with each later call failing, both failing, and the app failing; `set_env` saved
  but deploy refused, save refused, save unanswered; rollback to a given deployment, to the live
  one, to one that never went live, to an unknown one, with nothing live, with no earlier image,
  during a deploy; an unanswered rollback sent once; `list_apps` with an app token; no login;
  an error not naming the folder's app; annotations; schema and parser agree.
- **Secret canary** (`secret_test.go`): a session through every tool against an API that sends
  env values back, repeats the token and a value in error messages, and whose app logs the
  token. Neither standard output, nor any JSON-RPC error message, nor any `content[*].text`
  (isError results included) holds the token or a value; the test also checks it covered
  12 results (4 `isError`, 2 of them `invalid_arguments`: a `NAME=value` name and an argument
  named like the secret) and 2 JSON-RPC errors (a tool named like the secret, and arguments
  that are an array holding it). `cmd`'s `TestMCP_NoSecretOnEitherStream`
  runs the real `kx mcp` command and checks standard error too (the cmd harness fails any test
  whose stdout or stderr holds a whole token).
- **Mutation checks** (run by hand, not committed): removing the redactor, the env-value
  hiding, the value redaction in API errors, the single-send rollback, the `error_message`
  drop, or the forgetting of the folder's app each makes a test fail. After the review:
  dropping the CallToolRequest check on `arguments`, or the tool-level `set_env` check, each
  makes a test fail; so does removing, in `scripts/e2e_mcp_test.sh`, the hidden-value check,
  the token check, the read-only check, or the unsetting of `GITHUB_ACTIONS`. For
  `create_app` (`TestTools_CreateApp`, argument cases, happy paths, canary): retrying the
  create when unanswered, dropping `may_have_created`, the token message, or `app_created`
  and `app_id`, creating again after a failed deploy, naming the app in the 409 message,
  letting a port above 65535 through, and changing or dropping the deploy's key each make a
  test fail; in the script, calling `create_app` without the opt-in, with the e2e token instead
  of `KX_E2E_CREATE_TOKEN`, not checking or not masking that token, or needing one deploy
  instead of two each make the self-test fail.

## Real-client check (Claude Code)

Run on 2026-12-19 with Claude Code 2.1.351 (`claude -p`, model `haiku`), against a local fake
Kubernetix API on 127.0.0.1 and a kx binary built from this branch (as 1.4.0-local: the release
was still planned as 1.4.0 then).

- **Isolation.** kx got a temporary `KX_CONFIG_DIR` (holding the public test-vector token, never
  printed) and a temporary `HOME`; `KX_API_URL` pointed at the fake. The server was given with
  `--mcp-config <temp file> --strict-mcp-config`, plus `--tools ""` (no built-in tools),
  `--no-session-persistence`, `--setting-sources project` from an empty folder, and
  `--output-format stream-json`. Nothing was registered with `claude mcp add`. Afterwards
  `~/.claude.json` mentioned neither `kubernetix` nor the wrapper, had no entry for the scratch
  folder, and the user's settings files were unchanged. A wrapper kept a copy of the protocol
  traffic; the token appears in none of the files left behind (checked), and the token files
  were deleted.
- **Negotiation.** Claude Code first sent `server/discover` (with 2026-07-28 in `_meta`); kx
  mcp answered `-32601`; Claude Code then sent `initialize` with **2025-11-25**, and kx mcp
  answered **2025-11-25**. Then `notifications/initialized` (no answer) and `tools/list` (8
  tools; this was before `create_app`). Claude Code listed all eight as `mcp__kubernetix__*`,
  server status "connected".
- **Read-only tools are not run without a grant.** With no `--allowedTools`, the model called
  `list_apps` and Claude Code refused it ("Claude requested permissions to use
  mcp__kubernetix__list_apps, but you haven't granted it yet"); the call never reached kx.
  So `readOnlyHint` does not make Claude Code skip the permission step: the user allows the
  read tools once (or with `--allowedTools`), as with any MCP server.
- **With the two tools allowed** (`--allowedTools mcp__kubernetix__list_apps,mcp__kubernetix__app_status`):
  `list_apps`, then `app_status` with the id it found, both `isError: false`, no permission
  denials, and the answer "shop-api is ready; newest deployment is version 15 with status ready,
  and 2 of 2 replicas are ready." The fake API saw exactly `GET /apps`, `GET /apps/{id}`,
  `GET /apps/{id}/deployments?limit=5` and `GET /apps/{id}/replicas`. kx wrote nothing to
  standard error. Claude Code accepted the `mimeType` on text content (it ignores it).

## create_app (owner decision, 2026-12-19)

An agent could only deploy to an app that already existed; `create_app` takes it from nothing
to a running app. As specified: image apps only; arguments `name` (the API's pattern
`^[a-z0-9]+(-[a-z0-9]+)*$`, at most 63), `image_url` and an optional `port`; no git, upload,
size, quality tier, sandbox, regions or secrets, so the plan's defaults apply. It follows
`kx deploy`'s new-app path (`internal/deploy/deploy.go`, `CreateApp` with `SourceType:
"image"`): `POST /apps`, then `POST /apps/{id}/deployments` with one Idempotency-Key (retried
with that key on 502/503/504, as `deploy`), and returns `{app, deployment, note}`: the app
(id, URL, with variable values hidden as everywhere) and the deployment (id, status), as
`deploy` returns its deployment. Annotations: not read-only, not destructive, not idempotent,
open world; the description says it creates a NEW app that may count against the plan's app
limit, and how to read each failure.

- **Sent once.** The create carries no key (Kubernetix doesn't deduplicate it), and the API
  client never retries a POST without one; the tool also sets `MaxRetries = 0` on its copy of
  the client to make that plain (removing that line alone changes nothing a test can see).
  With no clear answer (502/503/504, timeout, network) the result is an error with
  `may_have_created: true` and a fix that says to look with `list_apps` first.
- **Never a second app.** Once the create succeeds, nothing creates again. If the first
  deploy doesn't start, the error says "Kubernetix created the app (app_id …), but its first
  deploy didn't start." before the deploy's own reason, with `app_created: true`, `app_id`,
  `deployed: false` (and `may_have_started: true` when unanswered), and a fix that says to
  deploy to that id rather than create again.
- **Name taken (409 `duplicate_app`):** "An app with that name already exists in the
  organization.", fix "Deploy to the existing app with deploy (its app_id is in list_apps), or
  call create_app with another name." It doesn't look the app up (one more request) and doesn't
  repeat the name.
- **Token (403 `token_not_allowed`):** whatever the reason (a token for one app, or no Deploy),
  "This token can't create apps: creating one needs a token for every app in the organization,
  with the deploy permission.", fix "Use your kx login (run kx login in a terminal), or set
  KX_TOKEN to a token for all apps with the Deploy permission (Settings → API tokens)." The
  code stays Explain's (`token_app_mismatch` for a one-app token, else `token_not_allowed`),
  with the token's prefix and name.
- **Plan limit (402 `tier_limit_exceeded`, `max_apps`):** Explain's `plan_limit_reached`
  ("… has reached its plan's limit for apps."), and every tool's API errors now carry
  `limit_name` when Kubernetix gives one.
- **Port:** 8080 when not given, the port `kx deploy` gives an image app (kx can't see which
  port an image listens on), advertised as the schema's `default`. 1 to 65535: the schema
  gained a refusing maximum (`top`), since the existing `max` caps (right for `limit`, a guess
  for a port). As with `limit`, a number sent as a JSON string ("8080") is accepted.
- **Arguments** are checked like every tool's (`invalid_arguments`, nothing repeated), and
  nothing is sent when they don't fit.
- **The README's allow list stays the five read tools**; it now says Claude Code keeps asking
  before `create_app` too, and that the apps it makes stay until a person deletes them.

## Allowing the read tools in Claude Code (CODE-1)

The real-client check showed that Claude Code asks before every MCP tool, read-only ones
included. The README now says how to allow the five read tools by name, and only them, so
`deploy`, `rollback` and `set_env` still ask. It uses only what Claude Code documents (fetched
2026-12-19):

- **`permissions.allow` in a settings file.** code.claude.com/docs/en/permissions, section
  "MCP": "To match one tool, write its full name, `mcp__<server>__<tool>`"; "`mcp__puppeteer`
  matches any tool provided by the puppeteer server"; "`mcp__puppeteer__*` ... also matches
  all tools from the puppeteer server". code.claude.com/docs/en/settings: the example
  `{"permissions": {"allow": [...]}}` in `~/.claude/settings.json`; the scopes table (user
  `~/.claude/settings.json`; project local `.claude/settings.local.json`, "You, in this one
  project only"); allow lists from several files are merged.
- **`/permissions`.** code.claude.com/docs/en/permissions, "Manage permissions": "You can view
  and manage Claude Code's tool permissions with `/permissions`. The dialog lists all
  permission rules and the settings.json file each rule comes from."
- **`--allowedTools` for `claude -p`.** code.claude.com/docs/en/cli-reference:
  "`--allowedTools`, `--allowed-tools`: Tools that execute without prompting for permission",
  with the permission rule syntax. The real-client check used exactly this form.
- **`.mcp.json` has no allowedTools field** in code.claude.com/docs/en/mcp, so the README
  claims none. The README warns against `mcp__kubernetix` and `mcp__kubernetix__*`, which
  allow every tool, the three that change an app included, and doesn't suggest the shared
  `.claude/settings.json`: its allow rules apply to everyone in the project, and only after
  each person trusts the folder.

## `KX_TOKEN` in a client's configuration

The README first gave `"env": {"KX_TOKEN": "${env:KX_TOKEN}"}` for every client; that is
VS Code's form. It now gives one form per client whose docs (fetched 2026-12-19) say how:

- **Claude Code** `.mcp.json`: `${VAR}` or `${VAR:-default}` "in a server's `command`,
  `args`, `env`, `url`, or `headers` value" (code.claude.com/docs/en/mcp, "Environment
  variable expansion in .mcp.json").
- **VS Code** `.vscode/mcp.json` (editor-managed): `${env:NAME}`; the portable Copilot format
  takes `${NAME}` (code.visualstudio.com/docs/agents/reference/mcp-configuration, the table
  of differences between the two formats).
- **Left out:** Claude Desktop, whose only documented `env` example holds literal values
  (modelcontextprotocol.io, "Connect to local MCP servers"), and Cursor, whose docs URL now
  redirects to another product's page, so I couldn't confirm its syntax from Cursor's own
  docs. For those, `KX_TOKEN` in the environment kx mcp starts in is the documented route.

## E2E script (TEST-1)

`scripts/e2e_mcp_test.sh run <kx>` takes `scripts/e2e.sh`'s environment (`KX_TOKEN`, never
printed; `KX_E2E_APP`; `KX_ORG`; `KX_E2E_WORK`; `KX_E2E_TIMEOUT`; `KX_E2E_BASE_IMAGE`) and
its style (one PASS/FAIL/SKIP line per check, GitHub annotations and step summary, later
checks skipped once one they need fails, exit 1 on any failure). Each check starts `kx mcp`
as an agent would, without a terminal and as "any other CI", sends `initialize` (2025-11-25),
`notifications/initialized` and its requests, and reads the answers with `jq`. Its 13
checks: version, initialize, tools-list (the nine tools exactly, `readOnlyHint` only on the
five read tools), list-apps (the e2e token is for one app, so the app-token path), get-app
(no value shown), app-status (no warnings), get-logs, usage (at least one deploy left),
invalid-arguments, deploy (one deploy of `KX_E2E_BASE_IMAGE`, the image `e2e.sh` deploys with
`--image`), deploy-live (`app_status` until that deployment is ready, within
`KX_E2E_TIMEOUT`) and deploy-url (the page is served), and secrets (no session printed the
token). It never calls `rollback` or `set_env`. A kx older than 1.3 skips the run; a kx 1.3
without `kx mcp` fails.

`create_app` is behind an explicit opt-in, because the app it makes stays: kx mcp deletes
nothing. Without `KX_E2E_CREATE_APP` the run prints `SKIP create-app` and never calls it. With
`KX_E2E_CREATE_APP=<a new app's name>` it calls `create_app` once with `KX_E2E_CREATE_TOKEN`
(the e2e token is for one app and gets 403, so a token for all apps with Deploy is needed;
default `KX_TOKEN`; never printed, and checked in every session's output like `KX_TOKEN`),
then `app_status` until that app is live (create-app-live), needs two deploys left instead of
one, and prints `WARN create-app: <name> (<id>) is left in <org>: ... a person must delete it
in the dashboard` (a warning annotation on GitHub). Deleting it is left to a person. The
self-test covers the skip, the opt-in run, the one-app token's refusal, a create whose deploy
didn't start (the warning still names the app), a created app whose deploy fails, the create
token printed, too few deploys left, and the opt-in naming the e2e app (exit 2).

`scripts/e2e_mcp_test.test.sh` tests it as `e2e.test.sh` tests `e2e.sh`: its functions, then
whole runs against a fake kx whose `kx mcp` answers JSON-RPC from a state folder, and a fake
curl as the app: a full run, kx 1.2, a kx 1.3 without `kx mcp`, and bugs (another protocol
version, a missing tool, a delete tool, a read tool not read-only, the app not listed, a value
shown, the token printed, bad arguments as `-32602`, an `app_status` warning, no deploys left,
a refused deploy, a failed deployment, one that never goes live, a stale page), plus the
missing settings. No workflow runs either script; `ci.yml` only shellchecks them, with every
script in `scripts/`.

Dry run with the real binary: `scripts/e2e_mcp_test.sh run` with kx built from this branch
(1.4.0-local, before the release became 1.3.0), `KX_API_URL` pointed at a local fake
Kubernetix on 127.0.0.1 (an app-scoped token, `GET /apps` refused as for the e2e token, a
deployment that goes ready on the third look, the app's page at `/site`), and a throwaway
well-formed token, deleted afterwards:
13 passed, 0 failed, exit 0. The fake saw one `POST .../deployments` and no `rollback` or
`env` request; neither the run's output nor any session log held the token, the variable's
value or the deployment's internal `error_message`. That checks the script against the real
`kx mcp` output shapes, not only the fake kx's. Again with `create_app` (a second fake with a
one-app token and an all-apps token, both throwaway and deleted): with the opt-in, 15 passed,
exit 0, one `POST /apps` whose body was `{"name":…,"source_type":"image","image_url":…,
"port":8080}`, and the app it made went live; with the opt-in but only the one-app token,
create-app failed with "This token can't create apps: …" and the fix above, exit 1. No token
in any output.

## Overlap with kx import (now 1.4.0)

Both branches add to these files; every change here is additive, and `claude/kx-import` was
read, never edited.

| File | kx import | kx mcp | When merging |
|---|---|---|---|
| `cmd/root.go` | `"import"` after `"apps"` in `commandOrder` | `"mcp"` after `"scale"` | Same line: a textual conflict. Keep both. |
| `cmd/commands_test.go` | `"import"` in the "More commands" list | `"mcp"` in the same list | Same line: keep both. |
| `cmd/testdata/help.golden` | an `import` line after `apps` | an `mcp` line after `scale` | Separate hunks; regenerate with `go test ./cmd -update` and review. |
| `CHANGELOG.md` | `## 1.3.0` under `## Unreleased` | `## 1.3.0 (2026-12-21)` under `## Unreleased` | Same heading: kx import's section becomes `## 1.4.0`, above this released 1.3.0. |
| `README.md` | "Import a Kubernetes file", before "Your apps"; other lines | "AI agents (kx mcp)" before "Configuration"; one row in the "Your account" table | Separate places; should merge cleanly. |
| `CONTRIBUTING.md` | the dependencies line | a layout-table row for `internal/mcp` | Separate places. |
| `Makefile` | two fuzz lines at the end of `fuzz` | two fuzz lines after the deploy ones | Separate places. |
| `internal/kxerr/kxerr.go` | new errors | not changed | No overlap. |
| `go.mod`, `go.sum` | `gopkg.in/yaml.v3` | not changed | No overlap. |

kx mcp's own code is in `internal/mcp/` and `cmd/mcp.go`, which kx import doesn't touch. kx
import's `cmd/session.go` changes don't affect `cmd/mcp.go`, which builds its `Session` from
the same fields.

## For the owner

1. **E2E gate** (deviation 19): `scripts/e2e_mcp_test.sh` is ready but unrun against the real
   API. Run it in `e2e.yml` after `scripts/e2e.sh run` (it deploys once more, so the gate
   needs one more deploy a day), run it by hand before a release, or leave it out? kx 1.3.0
   ships with it unwired: the release's e2e gate runs only `scripts/e2e.sh`. Its self-test
   could also run in `ci.yml` beside `e2e.test.sh` (45 s); it isn't added either.
2. **Input-validation errors: resolved.** The spec confirms them as tool execution errors
   (see "Arguments"); kx mcp now answers so in every version. The design's `-32602` for bad
   arguments should be updated to match.
3. **Docs page:** the agent section should copy the README's "allow the read tools" paragraph,
   with the five names, `/permissions` and `--allowedTools`.
4. **create_app in the e2e run:** off unless `KX_E2E_CREATE_APP` is set. Running it needs a
   second secret (a token for all apps with Deploy) and a person to delete each app it makes;
   a fixed name would fail with 409 from the second run on.
