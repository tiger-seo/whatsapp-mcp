---
description: "Implementation tasks for HTTP Daemon and Shared Session"
---

# Tasks: HTTP Daemon and Shared Session

**Input**: [Spec](spec.md), [plan](plan.md), [research](research.md), [data model](data-model.md), [HTTP endpoint contract](contracts/http-endpoint.md), [command contract](contracts/cli.md), [quickstart](quickstart.md), and `.specify/memory/constitution.md`.

**Format**: `[ID] [P?] [Story?] Description`. `[P]` marks separate files with no unmet dependencies once the stated prerequisite or phase is complete. Paths are relative to the repository root. Write the story tests first and observe the expected failures. Automated work uses temporary private data, synthetic fixtures, `httptest`/loopback listeners and `internal/wasim` only; no real account, no new dependency, no SDK or whatsmeow pin change. Always `CGO_ENABLED=0`. Do not cite requirement IDs (FR-, SC-, F01, ...) in code comments.

## Current state: Not started

Design artifacts are committed. Open gates: feasibility (T001-T007), owner design review (T008), then implementation.

## Phase 1: Setup and Feasibility

**Purpose**: Prove the session-router design with synthetic probes before any production change. Harness sources live under `specs/010-http-daemon-connect/testdata/feasibility/` (inside this module so they can import `internal/...`); run each package explicitly because `./...` skips `testdata`. Do not run this phase through `/speckit-implement`. Use Go 1.27.4, the exact pins in `go.mod`, and go-sdk v1.8.0.

- [ ] T001 Confirm the baseline in `specs/010-http-daemon-connect/feasibility.md` (create it, `**Status**: Draft`): exact pins in `go.mod`, the SDK symbols the plan relies on (`StreamableServerTransport`, `StreamableClientTransport`, `Server.Connect` through `internal/mcp/server.go`), the CI targets in `.github/workflows/ci.yml`, and the probe plan for F1-F5.
- [ ] T002 [P] Write and run F1 in `specs/010-http-daemon-connect/testdata/feasibility/router/router_test.go`: connect `sdk.StreamableServerTransport{SessionID: rand.Text()}` through `internal/mcp` `Server.Connect` (guard attached, SDK-internal `connection.server` and `toolLookup` left nil) and drive it with the SDK `StreamableClientTransport` through `initialize`, `notifications/initialized`, `tools/list`, a `tools/call`, a guard `busy` reply, `notifications/cancelled` for a running call, and `DELETE`; a closed session answers 404. Record every behaviour that differs from the SDK handler.
- [ ] T003 [P] Write and run F2 in `specs/010-http-daemon-connect/testdata/feasibility/admission/admission_test.go`: with a session's tool credit held, further calls get `busy` without starting a handler; with the in-flight and session limits reached, requests are refused before the SDK reads the body; an over-size body never reaches the SDK's batch reader.
- [ ] T004 [P] Write and run F3 in `specs/010-http-daemon-connect/testdata/feasibility/stop/stop_test.go` using `internal/wasim`: closing sessions while a tool runs cancels it, handlers return, the HTTP server stops within a 5 s wait, and the quiet-stop check passes with the HTTP server running and after it stops (no counted goroutine left). Keep the stop order work cancel -> `Disconnect` -> fence -> barrier -> library context unchanged.
- [ ] T005 [P] Write and run F4 in `specs/010-http-daemon-connect/testdata/feasibility/relay/relay_test.go`: a relay of the existing `framedTransport` to `sdk.StreamableClientTransport` (`MaxRetries: -1`, `DisableStandaloneSSE: true`, no proxy, loopback-only peer check, redirects refused, response body cap 8 MiB + 64 KiB) over a stub router passes every message unchanged, refuses redirects and over-size responses, refuses a `localhost` mapped to a non-loopback peer, sends `DELETE` on stdin EOF, and keeps stdout protocol-only when the daemon stops mid-call.
- [ ] T006 [P] Write and run F5 in `specs/010-http-daemon-connect/testdata/feasibility/latch/latch_test.go`: list which authenticated client inputs reach the SDK server logger at error level (the SDK error latch that stops the process) through the HTTP transport, and show that unauthenticated or router-refused requests never do.
- [ ] T007 Run T002-T006 natively on Windows, Linux and macOS (local or approved CI runners; a temporary CI matrix job needs owner approval and is removed afterwards, as in feature 009) with `CGO_ENABLED=0`:

  ```sh
  go test -count=1 ./specs/010-http-daemon-connect/testdata/feasibility/router ./specs/010-http-daemon-connect/testdata/feasibility/admission ./specs/010-http-daemon-connect/testdata/feasibility/stop ./specs/010-http-daemon-connect/testdata/feasibility/relay ./specs/010-http-daemon-connect/testdata/feasibility/latch
  go vet ./specs/010-http-daemon-connect/testdata/feasibility/router ./specs/010-http-daemon-connect/testdata/feasibility/admission ./specs/010-http-daemon-connect/testdata/feasibility/stop ./specs/010-http-daemon-connect/testdata/feasibility/relay ./specs/010-http-daemon-connect/testdata/feasibility/latch
  ```

  Record in `feasibility.md`: source commit, exact commands, dates, OS/architecture, counts, exit codes read from the commands themselves, and limits. WSL2 and cross-builds are not native evidence. Set `**Status**: Verified` only when every gate passes or is listed as an owner-accepted limit or the control of a named task. If a gate fails, stop and revise the design (for example the SDK handler with a pre-dispatch HTTP guard); an SDK pin change is an owner decision.
- [ ] T008 Create the "Owner reviews" table in `specs/010-http-daemon-connect/verification.md`; commit the feature directory (including `tasks.md`, harness sources and the verified `feasibility.md`); run the `owner-judge` agent in design mode; record date, reviewed commit, verdict and owner decision. Confirm `.claude/hooks/owner-review-gate.sh` accepts only a current design `PASS` that covers `feasibility.md`. `BLOCK`, stale evidence or a scoped `CONCERNS` does not clear this gate.

**Checkpoint**: Feasibility verified and design `PASS` before any production task.

## Phase 2: Foundational Prerequisites

**Purpose**: Settings, token package and shared tool wiring that all stories need. All work here requires T008.

- [ ] T009 [P] Register `listen` and `connect` in `internal/config/setting.go` and `internal/config/config.go` (one descriptor and one `Config` field each); add precedence, no-I/O and invalid-startup tests in `internal/config/http_settings_test.go`. `listen`: flag `--listen` / env `WHATSAPP_MCP_LISTEN` / TOML `listen`, default `127.0.0.1:8000`, "`host:port`; host is an IPv4 loopback literal (127.0.0.0/8), `::1` in brackets, or `localhost` (bound as `127.0.0.1`, never resolved); port 1-65535. Anything else fails at startup. Used by `serve` only." `connect`: flag `--connect` / env `WHATSAPP_MCP_CONNECT`, "not allowed in the file", default empty (embedded), "Absolute `http` URL, host a loopback literal or `localhost`, explicit or default port, path exactly `/mcp`, no user info, query or fragment. Used by `stdio` only; set for any other command it fails at startup." Exit code 2 for invalid values. Change the help text of `media_download_enabled`, `send_allowed_recipients` and `send_allowed_dirs` in `internal/config/send_settings.go` and `internal/config/setting.go` from "embedded stdio" to "stdio and serve". Reject `0.0.0.0`, `[::]`, a LAN address, a host name other than `localhost`, and port 0 in tests.
- [ ] T010 [P] Implement `internal/token/token.go` and `internal/token/token_test.go` (token file `<data dir>/http-token`). Value: "`wamcp_` + unpadded base64url of 32 bytes from `crypto/rand` (49 ASCII characters)." File content: "The value plus one `\n`; nothing else. Read at most 128 bytes; any other content is invalid." Provide: `Load` (through `private.CheckFile` and `private.OpenFile`, 128-byte cap, exact format only), `Create` (private exclusive temporary file with `O_CREATE|O_EXCL`, write, sync, publish with `os.Link` to the final name so an existing entry is never replaced, remove the temporary name in every outcome; fail closed with a clear message when hard links are unsupported) and `Replace` (private exclusive temporary file, write, sync, rename over the final name, remove the temporary name in every outcome). Errors name the problem and the remedy (`token --new` for invalid content; the platform's permission command for an unsafe file) and never contain the token. Tests: 129-byte file, malformed contents, truncated file, symlink, extra permissions, second hard link, a pre-existing entry on `Create`, and temporary-name cleanup on each failure; unsafe or invalid files stay unchanged. Native private-file tests per platform in `internal/token/token_unix_test.go` and `internal/token/token_windows_test.go`.
- [ ] T011 Extract the tool wiring shared by `stdio` and `serve` from `runStdio` in `cmd/whatsapp-mcp/commands.go` into one function (read tools, send service with `prepareSending`, download service, diagnostics, tool-store and device-fault signals) in `cmd/whatsapp-mcp/toolwiring.go`. `stdio` behaviour and output must stay byte-identical; the existing `go test ./cmd/whatsapp-mcp ./internal/mcp` suites must pass unchanged. `serve` and `stdio` must never share a policy source other than this function. Depends on T008.
- [ ] T012 [P] Add the HTTP bounds and refusal-counter types in `internal/mcp/http_limits.go` and `internal/mcp/http_limits_test.go`, using the plan's constants: 16 open connections; 16 KiB headers, 5 s to read them; 64 KiB body, 512 KiB only for a `tools/call` of `send_message`, `send_file` or `send_audio_message`, read through a 512 KiB + 1 cap within 15 s; 8 MiB per response message checked before encoding; 2 min 30 s write timeout; 60 s keep-alive idle; 8 sessions; 10 min session idle; 16 requests in flight across all sessions. Refusal counters per reason `host_origin`, `unauthenticated`, `not_found`, `method`, `body`, `session`, `capacity`, each reported as one summary line with its count at most once per 60 s and reset when reported; no client value (token, header, path, body, address) is kept. Tests use the production constants; a fake clock drives the 60 s summary rate.

**Checkpoint**: Settings, token file and shared wiring work without any HTTP listener.

## Phase 3: User Story 1 - Run one long-lived WhatsApp service for network clients (P1, MVP)

**Goal**: `serve` offers the twelve tools at `http://127.0.0.1:8000/mcp` behind a generated bearer token, with the same results and policies as embedded `stdio`, bounded and stopping in the existing order.

**Independent test**: Start `serve` on a seeded temporary data directory with the simulated account; connect the SDK HTTP client with the token, list the tools and call every tool; compare each result with the same call over embedded `stdio`.

### Tests for US1

- [ ] T013 [P] [US1] Router abuse and ordering tests in `internal/mcp/http_router_test.go` (`httptest` plus real loopback listeners). Cover the ordered checks of [the endpoint contract](contracts/http-endpoint.md): `Origin` present (any value) and a foreign or DNS-rebinding `Host` get `403` before the token check; every method and path without, with a wrong, malformed, `Basic`-scheme, duplicated or old token gets `401` with `WWW-Authenticate: Bearer`, creating no session and running no tool and reading no store; authenticated other paths `404`; `GET` and other methods `405` with `Allow: POST, DELETE`; wrong `Content-Type` `415`; missing `Accept` values or a `Last-Event-ID` `400`; a batch body, two messages, deep nesting and duplicate keys `400`; a 65 KiB non-send call `413` before the SDK; a 513 KiB send call `413`; no `Mcp-Session-Id` on a non-`initialize` request `400`; an unknown, reused-after-`DELETE`, idle-closed or post-restart session ID `404`; a session ID without the token `401`. Refusal bodies are fixed short texts that never echo a header, the path, the body or the token.
- [ ] T014 [P] [US1] Boundary tests for every budget row of the plan in `internal/mcp/http_bounds_test.go`, one valid call in another session immediately after each over-limit case: 16 connections held and a 17th closed at accept, a valid call on a freed slot succeeds; headers 16 KiB accepted, larger `431`, slow-header connection closed at 5 s; body exact and +1 byte for both bounds, slow body closed at 15 s; maximum-size reply delivered, over-size reply closes only its session; a send held for 2 min 14 s still replies (fake clock); keep-alive idle closed at 60 s; a 9th `initialize` gets `503` with `Retry-After: 5` and no session; an idle session closes at 10 min and its ID answers `404`; a 17th in-flight request gets `503` with `Retry-After: 1` before the SDK and the next one succeeds.
- [ ] T015 [P] [US1] Policy parity and shared-limit tests in `internal/mcp/http_tools_test.go` using the SDK client against the router and the guarded in-memory transport: every tool's result and documented error cases equal the same calls over embedded `stdio` on the same seed; send and download are denied exactly as over `stdio` with an empty `send_allowed_recipients` and with `media_download_enabled = false`, with nothing sent, fetched or written; two sessions' concurrent sends give one run and one `busy`; the send and lookup rate limits count both sessions; no header, session property or argument widens a policy.
- [ ] T016 [P] [US1] Command tests for `serve` in `cmd/whatsapp-mcp/serve_test.go` with `wasim`: first start creates `http-token` privately, prints one stderr line with the listen address and writes nothing to stdout; startup refusals (`--listen 0.0.0.0:8000`, `[::]`, a LAN address, a host name, port 0, an address in use, an unsafe or invalid token file, any `connect` value) each stop within 5 s naming the cause with exit 2 or 1 as in [the command contract](contracts/cli.md) and with zero connection attempts on the simulated account; unpaired data directory serves offline reads and starts no pairing; SIGINT/SIGTERM stop in the existing quiet-stop order with exit 0; a device storage fault, terminal ingest failure, tool store failure, diagnostics failure and SDK internal error stop with exit 1. Add Ctrl+C/Ctrl+Break coverage on Windows in `cmd/whatsapp-mcp/serve_windows_test.go`.
- [ ] T017 [P] [US1] Diagnostics and flood tests in `internal/mcp/http_diagnostics_test.go`: 10,000 unauthenticated requests produce at most one summary line per reason per 60 s and no diagnostics-queue failure; start, session open and close lines carry no session ID, token, header value, body or client address; a guard failure closes only its own session.

### Implementation for User Story 1

- [ ] T018 [US1] Implement the session router in `internal/mcp/http.go`: one `http.Handler` applying the ordered checks 2-9 of [the endpoint contract](contracts/http-endpoint.md) before anything reaches the SDK (Host/Origin, constant-time `crypto/subtle` bearer comparison, path, method, headers, body validated with the existing `validateFrame` rules and the send-tool size exception, session lookup, in-flight slot). Only an `initialize` POST creates a session: `sdk.StreamableServerTransport{SessionID: rand.Text()}` connected through `Server.Connect` so the session has the same per-session guard as `stdio`; later requests go to that transport's `ServeHTTP`. Remove a closed session's ID at once. Enforce the idle close (a session with requests in flight is not idle), the 8-session and 16-in-flight limits and the 8 MiB response preflight on the session connection. Depends on T012; makes T013, T014, T015 and T017 pass.
- [ ] T019 [US1] Add the HTTP server wrapper in `internal/mcp/http_server.go`: `net/http.Server` with the T012 timeouts and `MaxHeaderBytes`, a listener that closes connections over 16 at accept without reading, `Shutdown` that closes the listener, closes every session (cancelling running calls through their session context) and waits for handlers up to 5 s. Late handlers must not release store or owner leases early. Depends on T018.
- [ ] T020 [US1] Implement `runServe` in `cmd/whatsapp-mcp/serve.go` (replacing the not-implemented stub in `cmd/whatsapp-mcp/commands.go`): settings validation (non-loopback `listen` or any `connect` value exits 2, nothing opened) -> lock -> store -> token load-or-create -> bind the listener -> `prepareSending` -> owner attach -> shared tool wiring from T011 -> serve HTTP. Any failure before the owner attach ends without a connection attempt. Register the stop steps so the order is listener closed -> sessions closed -> handlers awaited (5 s) -> the existing owner, store and lock stop order, lock released last; never swap the fence and the barrier. Device storage fault, terminal ingest failure, tool store failure, diagnostics failure and SDK internal error stop `serve` with exit 1 through the same signals `runShell` uses for `stdio`. Logs and diagnostics on stderr, nothing on stdout. Update `serve` usage and help in `cmd/whatsapp-mcp/cli.go`. Depends on T010, T011, T019; makes T016 pass.
- [ ] T021 [US1] Run T003/T004's quiet-stop expectations again in production form: add a `serve` quiet-stop regression to `cmd/whatsapp-mcp/serve_stop_test.go` with `wasim` (HTTP server running, sessions open with a tool call in flight, then stop: no counted goroutine left, order test unchanged). Use `WA_MEASURE`-style repetition (at least 50 stops) only if T004's pass rate was below 100%. Depends on T020.

**Checkpoint**: US1 works alone: HTTP clients use all twelve tools under the stdio policies, bounded, with an orderly stop. This is the MVP; it is not release approval.

## Phase 4: User Story 2 - Share the running service with a desktop assistant (P2)

**Goal**: `stdio --connect <url>` relays one stdio MCP session to the running daemon without opening the store or the lock, and plain `stdio` explains `lock_held`.

**Independent test**: Start `serve` on a seeded directory; run `stdio --connect` from a native pipe harness; call every tool and compare with direct HTTP; run a second `--connect` session at the same time.

### Tests for US2

- [ ] T022 [P] [US2] Relay tests in `internal/mcp/proxy_test.go` against the real router from T018: messages pass unchanged both ways; every redirect is refused; a response over 8 MiB + 64 KiB is refused; a `localhost` resolving to a non-loopback peer is refused (injected resolver/dialer); the proxy sends `Authorization` on every request and never a token in the URL; stdin EOF sends `DELETE` and exits 0; an unreachable daemon, refused token, ended session, slow daemon (2 min 45 s per request, fake clock) and a daemon stopped mid-call give a stderr reason, exit 1 and protocol-only stdout; stdio frame bounds (64 KiB, 512 KiB for a send call, 8 MiB output) match embedded `stdio`.
- [ ] T023 [P] [US2] Command and pipe tests in `cmd/whatsapp-mcp/connect_test.go` and native pipe tests in `cmd/whatsapp-mcp/connect_pipe_test.go` (plus `cmd/whatsapp-mcp/connect_pipe_unix_test.go` where the signal behaviour differs): refused URLs (`https`, a LAN address, credentials, a query, a fragment, another path, `connect` for a command other than `stdio`) exit 2 with empty stdout; an absent token exits 1 with "no token: start `serve` first"; an unsafe token file is refused unchanged; the proxy creates no data directory, takes no lock and opens no store (assert the directory is untouched, including a missing directory); embedded-only settings given with `--connect` are named on stderr as not applied; no fallback to an embedded session or another URL; plain `stdio` with `serve` running fails with `lock_held` and the message adds: "If `serve` is running, use `stdio --connect http://<listen>/mcp`. Do not kill the holder: an unclean stop needs offline recovery."
- [ ] T024 [P] [US2] Acceptance tests in `cmd/whatsapp-mcp/connect_acceptance_test.go`: two `--connect` sessions and one direct HTTP client make 100 interleaved read calls each with zero `lock_held`, every call succeeding or receiving the retryable `busy`; every one of the twelve tools matches embedded `stdio` and direct HTTP results on the same seed; 20 reads through `--connect` against the same call made directly, at least 19 within 1 s more than the direct call, recording the timings.

### Implementation for User Story 2

- [ ] T025 [US2] Implement the relay in `internal/mcp/proxy.go`: the existing `framedTransport` on the stdio side; `sdk.StreamableClientTransport` on the daemon side with `MaxRetries: -1`, `DisableStandaloneSSE: true`, an `http.Client` whose transport uses no proxy, a dialer that checks the connected peer is loopback, `Authorization` set on every request, each response body capped at 8 MiB + 64 KiB, 5 s to connect, 2 min 45 s per request, and `CheckRedirect` refusing every redirect. Copy messages unchanged; on stdin EOF close the client connection (sends `DELETE`); any HTTP or frame failure ends the relay with a stderr reason that never contains the token. Makes T022 pass.
- [ ] T026 [US2] Add the `--connect` path to `runStdio` in `cmd/whatsapp-mcp/connect.go` (and the call site in `cmd/whatsapp-mcp/commands.go`): validate the URL (absolute `http`, loopback literal or `localhost`, path exactly `/mcp`, no user info, query or fragment) -> read the token through `internal/token` (private, capped, same checks as `serve`; absent: exit 1) -> relay. Return before `runShell` so no lock, store, owner or data directory creation happens. Name embedded-only settings that were set as not applied. Add the `lock_held` hint for embedded `stdio`. Update the `stdio` usage in `cmd/whatsapp-mcp/cli.go`. Depends on T010, T025; makes T023 and T024 pass.

**Checkpoint**: US1 and US2 both work: desktop assistants and n8n share one session.

## Phase 5: User Story 3 - Know and control the token (P3)

**Goal**: The owner can print the token and replace it by a documented procedure.

**Independent test**: Create a token with `serve`, print it with `token`, stop `serve`, run `token --new`, restart `serve`, and show the old token gets `401` on new requests and that no old session survives.

### Tests for US3

- [ ] T027 [P] [US3] Command tests in `cmd/whatsapp-mcp/token_test.go`: print writes the token and a newline to stdout and nothing else, works while `serve` runs (no lock) and changes nothing; absent token exits 1 with "no token yet: start `serve` once, or run `token --new`" and creates nothing; unsafe, linked or invalid files exit 1 with the remedy and stay unchanged; `--new` takes the data directory lock and fails with `lock_held` ("stop `serve` first") while `serve` runs; after `serve` stops `--new` writes and prints a new token, exit 0, creates a missing data directory privately; after restart the old value gets `401` and every old session ID answers `404`; `status` output and the debug dump never contain the token or its file content.
- [ ] T028 [P] [US3] Secret-leak test in `cmd/whatsapp-mcp/token_leak_test.go`: run `serve`, the router abuse cases, `--connect`, and every failure path with a captured sink for logs at every level, stderr, stdout and diagnostics; the token value appears zero times except in `token`'s own stdout.

### Implementation for User Story 3

- [ ] T029 [US3] Implement the `token` command in `cmd/whatsapp-mcp/token.go` and register it in `commands()` in `cmd/whatsapp-mcp/cli.go` (usage, help and exit codes as in [the command contract](contracts/cli.md)): print path uses `internal/token` `Load` with no lock; `--new` acquires the data directory lock, creates the directory privately when missing, calls `Replace` and prints the value on stdout only. The token is never passed through the logger or an error value. Depends on T010; makes T027 and T028 pass.

**Checkpoint**: All three stories work independently.

## Final Phase: Polish and Cross-Cutting Concerns

- [ ] T030 [P] Document in `OPERATIONS.md`: `serve` startup order and exit codes, the endpoint and its bounds, `token` print and replace procedure (stop `serve`, `token --new`, restart, reconfigure every client), `stdio --connect` setup for Claude Desktop, n8n configuration with `Authorization: Bearer`, the n8n-in-Docker limitation (`host.docker.internal` needs host networking or a tunnel), loopback-only scope, the `lock_held` guidance, and the residual risks from research R7 (port squatting, token-holder powers, diagnostics flood stopping the daemon for all sessions, SDK error latch). Keep implemented and verified apart. Add the `serve` scope to `docs/backlog/008-rapid-send-diagnostic-overflow.md` and close the `serve` part of `docs/backlog/005-device-fault-command-wait.md` and `docs/backlog/009-second-stdio-session-lock.md`, keeping `docs/backlog/INDEX.md` in sync.
- [ ] T031 [P] Run the automated commands in `specs/010-http-daemon-connect/quickstart.md`, each with `CGO_ENABLED=0` and its exit code read from the command itself: `gofmt -l .` (empty), `go vet ./...`, `go mod verify`, `go build ./cmd/whatsapp-mcp`, `go test ./internal/token ./internal/config ./internal/mcp ./cmd/whatsapp-mcp -count=1`, `go test ./... -count=1 -timeout 30m`, the five cross-builds, `go vet ./internal/wa/testdata/cmd/session-check` with its test and build, and `go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...`. Run the native Windows, Linux and macOS private-file, listener and pipe checks (WSL2 recorded as WSL2, not native Linux). Check `git ls-files --eol` shows no `w/crlf`.
- [ ] T032 Consolidate T031 and SC-001 through SC-008 in `specs/010-http-daemon-connect/verification.md`: commands, dates, commit, platforms, counts, exit codes, timings (SC-006), the token search result (SC-007), negative side-effect checks, and the quickstart scenarios including the owner-guide walkthrough (SC-008). Record every unrun control, including any manual real-account step, as "not verified". Resolve failed gates before proceeding; no exception is approved.
- [ ] T033 Obtain a current `owner-judge` code review covering the committed implementation and evidence; record the verdict and reviewed commit in the "Owner reviews" table of `specs/010-http-daemon-connect/verification.md`. No pull request opening or merge on a stale or non-passing review; follow the constitution on `BLOCK`, `CONCERNS` and owner-approved parking.
- [ ] T034 Update the `## Current state` section of `AGENTS.md` and this file's `## Current state` for feature 010 (these sections are exempt from review staleness). Do not start a real-account run; any manual run (quickstart "Optional manual check") needs the owner's permission for each step, a new empty directory under `D:\tmp`, the binary built from a named commit, and the cleanup in AGENTS.md; record redacted results or mark it not verified.

## Dependencies and Execution Order

```text
T001 -> T002/T003/T004/T005/T006 -> T007 -> T008 (design PASS)
     -> T009/T010/T012 (T011 after T008) -> foundation checkpoint
     -> US1 T013-T017 (tests) -> T018 -> T019 -> T020 -> T021
     -> US2 T022-T024 (tests) -> T025 -> T026
     -> US3 T027-T028 (tests) -> T029
     -> T030/T031 -> T032 -> T033 (code PASS) -> T034
```

US2 needs the router from US1 (T018) and the token package (T010); US3 needs only T010 and the data directory lock, so T027-T029 can run in parallel with US2 once the foundation is done. All story tests precede their implementation and must be seen to fail first. T011 changes `runStdio`; do it before any task that edits `cmd/whatsapp-mcp/commands.go` (T020, T026) to avoid same-file conflicts.

### Parallel Examples

| Phase | Separate-file tasks after prerequisites |
| --- | --- |
| Feasibility | T002 router, T003 admission, T004 stop, T005 relay, T006 latch. |
| Foundation | T009 config, T010 token, T012 HTTP limits. |
| US1 tests | T013 router, T014 bounds, T015 policy parity, T016 `serve` command, T017 diagnostics. |
| US2 tests | T022 relay, T023 command and pipes, T024 acceptance. |
| US3 tests | T027 command, T028 leak search. |
| Polish | T030 documentation, T031 gates. |

## Implementation Strategy

1. Complete the feasibility and owner design gates, then the foundation. Do not run `/speckit-implement` while either gate is open.
2. Deliver and validate US1 as the synthetic MVP: authenticated, bounded HTTP access to the twelve tools under the stdio policies, with an orderly stop.
3. Add and independently validate US2 (`--connect`) and US3 (`token`) in order; US3 may run in parallel with US2.
4. Complete the cross-cutting evidence and reviews. A real-account action always needs the owner's separate permission.
