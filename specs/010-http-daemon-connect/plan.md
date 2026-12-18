# Implementation Plan: HTTP Daemon and Shared Session

**Branch**: `010-http-daemon-connect` | **Date**: 2026-12-11 | **Spec**: [spec.md](spec.md)

**Input**: Feature 010 specification and the 2026-12-11 access and transport decision in `docs/specification.md`
§8.11.

**Feasibility gate**: required

## Summary

`serve` gains an MCP Streamable HTTP endpoint at `/mcp` on a loopback address (default `127.0.0.1:8000`), behind a
generated bearer token stored privately in the data directory. It offers the same twelve tools under the same owner
policies as embedded `stdio`, built by one shared wiring function. A small session router in `internal/mcp` puts the
existing per-session admission guard in front of the SDK's exported per-session HTTP transport, and adds the HTTP
checks (Host and Origin, token, path, method, body, session and in-flight limits) before any message reaches the SDK.
`stdio --connect <url>` becomes a relay between the existing stdio framing and the SDK's HTTP client transport; it
opens no store and takes no lock. A new `token` command prints or replaces the token. See [research](research.md).

## Technical Context

**Language/Version**: Go 1.27, toolchain 1.27.4, `CGO_ENABLED=0`.

**Primary Dependencies**: Existing exact pins only: go-sdk v1.8.0 (`StreamableServerTransport`,
`StreamableClientTransport`), the whatsmeow fork `dc20f32f0d24`, modernc SQLite, the TOML registry, `x/sys`. Standard
library `net/http`, `crypto/rand`, `crypto/subtle`. No new dependency.

**Storage**: No schema change. One new private file, `<data dir>/http-token`.

**Testing**: `net/http/httptest` and real loopback listeners for the router; the SDK client transport against the
router; the guarded in-memory transport for unchanged tool behaviour; native pipe tests for the proxy's stdio side;
`internal/wasim` for the owner; native private-file tests for the token file. See [quickstart](quickstart.md).

**Target Platform**: The five G1 targets. Private-file and listener tests run natively on Windows, Linux and macOS;
cross-builds are not evidence of access control.

**Project Type**: Existing single Go CLI/MCP binary: one command changed (`serve`), one option added (`stdio
--connect`), one command added (`token`), two settings added (`listen`, `connect`).

**Performance Goals**: SC-006: a read through `--connect` within 1 s of the direct call in 19 of 20 runs. SC-003:
three concurrent clients × 100 calls with zero `lock_held`.

**Constraints**: Loopback only (§8.11, 2026-12-11). No REST, no TLS, no browser clients, no automatic reconnect, no
change to tool contracts, guard limits, send or download policies, or the quiet-stop order.

**Scale/Scope**: One owner, up to 8 concurrent MCP sessions; fixed budgets below.

## Constitution Check

*Pre-research gate: the spec's two product decisions are recorded in §8.11 (Principle X); Phase 0 may choose bounded
designs, not waive controls. Post-design gate: no violation or exception identified; feasibility evidence, runtime
proof and owner verdicts are pending and mandatory.*

| Principle | Post-design check |
| --- | --- |
| I | Implements G3, M2, C3, D1 `--connect`, D17 and M10 timeouts. M2's non-loopback permission is narrowed by the recorded §8.11 decision, not by this feature. D1–D18 unchanged. |
| II | Same module and binary; no new dependency; five target builds. |
| III | `serve` is the only owner; the proxy never opens the store or takes the lock; `token --new` takes the lock. No schema change. Token path absolute in the data directory. |
| IV | `stdio --connect` keeps protocol-only stdout and the stdio frame bounds. The token never reaches logs, errors, help, status or the debug dump; it is printed only by `token` on its own stdout. HTTP refusals are summarised, never per request. |
| V | Loopback bind and loopback-only proxy dial (checked on the connected peer). Token on every request, constant-time comparison, Host/Origin checks before authentication. Token from `crypto/rand`, private file via `internal/private`, no-replace publish, refusal with remedy. Every HTTP resource bounded (table below). Startup refuses invalid settings. |
| VI | Router, token and proxy tested with synthetic data, `httptest`, the SDK client and `wasim`; config precedence tests for the two settings; abuse tests below. |
| VII | Tools unchanged and identical over all transports (SC-001); the guard is reused per session. |
| VIII | No real-account step is required; a manual run needs per-step permission. |
| IX | No REST, no TLS, no Origin allow-list setting, no reconnect, no per-client tokens. Reuses the guard, framing, private files and config registry. |
| X | F01 and F02 decided by the owner on 2026-12-11 and implemented as FR-001/006/007/008/013; F03/F04 token file and lifecycle; F09/F10 bounds; F11 summarised diagnostics; F15/F16 no new dependency, pinned SDK. Residual risks (connection exhaustion, port squatting, token-holder powers, diagnostics flood, SDK error latch) are listed in [research R7](research.md#r7-residual-risks-to-record) and were accepted by the owner on 2026-12-18 (`docs/specification.md` §8.11). Every application bound is enforced; connection exhaustion and the diagnostics flood are availability residuals of F09, not unmet bounds. No High finding is deferred for an enabled capability. |

## Project Structure

```text
specs/010-http-daemon-connect/
  spec.md
  plan.md
  research.md
  data-model.md
  contracts/http-endpoint.md
  contracts/cli.md
  quickstart.md
```

`tasks.md`, `feasibility.md` and `verification.md` follow in later commands.

```text
cmd/whatsapp-mcp/   # serve wiring and order, shared tool wiring with stdio, token command, --connect path, lock hint
internal/config/    # listen and connect settings, validation, help text of the download setting
internal/mcp/       # HTTP session router (http.go), HTTP limits and refusal summary, proxy relay (proxy.go)
internal/token/     # token format, generation, private load, no-replace create, replacement
internal/private/   # a general no-replace publish and replace-over for a file in the data directory (T036)
OPERATIONS.md       # serve, token, --connect, loopback-only, residual risks, lock_held guidance
```

**Structure Decision**: The guard serves only the `initialize` lifecycle on every transport (T037,
[research R9](research.md#r9-one-protocol-handshake-on-every-transport)). The router lives in `internal/mcp` because
it must use the guard and framing types there; it never receives the owner or a writable store. Token handling is its own small package so that `serve`, `token` and
the proxy share one parser without importing `internal/mcp` into the command for token work. The proxy path in
`runStdio` returns before `runShell` opens the lock or the store.

## Request and Lifecycle

1. **Startup (`serve`)**: settings (refuse a non-loopback `listen`, refuse `connect`) → lock → store → token (load,
   or create when absent; refuse an unsafe or invalid file with its remedy) → bind the listener → run-marker check
   and startup reconciliation → `prepareSending` → owner attach → shared tool server → HTTP serve. The token and the
   bind come before the run-marker check and the reconciliation (which can take up to 10 minutes on a large store),
   so "address in use" and an unsafe token file are reported within 5 s (unless opening the store itself takes
   longer, as the first open after a migration can): `runShell` gets a start hook for `serve`
   that runs after the store opens and before `RunGuard`. Any failure before the owner attach ends without a
   connection attempt (FR-002).
2. **Request**: the ordered checks in [research R2](research.md#r2-what-the-router-itself-checks-and-in-what-order)
   and [the endpoint contract](contracts/http-endpoint.md). A new session is created only by an `initialize` POST
   and gets its own guard through `Server.Connect`. A refused request reaches neither the SDK nor any tool. A client
   that cancels a call or drops its request keeps its session: the response wrapper discards the reply it cannot
   deliver ([research R8](research.md#r8-replies-that-cannot-be-delivered)).
3. **Session end**: `DELETE`, idle timeout, a guard failure (the guard closes its session), or daemon stop. A closed
   session's ID is removed at once and answers 404, and the router waits for the session so that its guard entry is
   released.
4. **Stop** (the HTTP stop step is registered last, so the lifecycle's reverse order runs it first. `serve` uses its
   own lifecycle limit, `serveShutdownTimeout` = 5 s HTTP wait + the owner's unchanged 10 s `StopBound` = 15 s. The
   owner's limit still starts at `BeginStop`, so the quiet-stop window is the one that was measured. Embedded `stdio`
   keeps `shutdownTimeout` = 10 s): listener closed → every session closed (running calls cancelled through their
   session) → HTTP handlers awaited up to 5 s → server closed (not `Shutdown`, which waits 5 s for a connection that
   never sent a request, [feasibility F2](feasibility.md#findings-that-change-the-design)) → the existing owner, store and lock stop steps in their existing order. A late handler cannot
   release the lock early: store and owner leases retain their accounting to actual return. A device storage fault,
   terminal ingest failure, tool store failure, diagnostics failure or SDK internal error stops `serve` the same
   way, with exit 1 (closes `docs/backlog/005-device-fault-command-wait.md` for `serve`).
5. **Proxy (`stdio --connect`)**: settings → URL check → token read (private, capped) → relay. No lock, store, owner
   or data directory creation. The relay keeps reading stdin while a call runs (feasibility F4): every request is
   written on its own goroutine (at most eight), `initialize` and notifications are written in order, so a
   cancellation, a `ping` or a second call reaches the daemon at once; a ninth request is answered with `-32001`
   and reading goes on. The relay pings the daemon every 4 minutes, so a quiet
   client keeps its session. `server/discover`, a per-request protocol `_meta` and requests before the daemon session
   exists are answered by the relay as the guard answers them
   ([research R5](research.md#r5-stdio---connect-relay)) and never sent. A `503` is a retryable error for that
   request (code `-32001`), not the end of the relay. On stdin EOF: close the HTTP connection (sends `DELETE`), exit 0.
   On SIGINT, SIGTERM or Ctrl+Break: the same close within 5 s, exit 0. On any other HTTP or frame failure, or after
   passing on the SDK client's local error for a request that ended without a reply: stderr reason, exit 1.
6. **Protocol (every transport)**: the guard answers `server/discover` with `method not found`, refuses a `_meta`
   that names a protocol version, and serves only `initialize` and `ping` until an `initialize` has succeeded
   ([research R9](research.md#r9-one-protocol-handshake-on-every-transport)). Embedded `stdio` stops offering
   2026-07-28; its guard limits, tools and results are unchanged.

### Resource Budgets

Binary sizes. Design limits approved by the owner on 2026-12-18, not measurements. Boundary tests use the production constants.

| Resource | Limit and enforcement | Boundary evidence |
| --- | --- | --- |
| Connections | 128 open; a connection over the limit is closed at accept without reading. A `--connect` relay opens at most 10, so the 8 sessions the daemon allows stay at 80 or below and leave 48 for other clients. A refusal before authentication (`403`, `401`) answers with `Connection: close`, so a process without the token cannot keep slots occupied through keep-alive. One that keeps reopening connections can still take all 128, as can a direct client with the token, which is not held to the relay's cap (accepted residual, [research R7](research.md#r7-residual-risks-to-record)). | 128 held + 129th closed; a valid call on a freed slot succeeds; connections that only got `401`/`403` are closed by the server and the slots are free; eight relays at their cap plus another client are all accepted. |
| Request headers | 16 KiB (`MaxHeaderBytes`; Go adds its fixed 4 KiB slack), 5 s to read them. | 16 KiB accepted, larger refused (431); slow-header connection closed at 5 s. |
| Request body | 64 KiB; 512 KiB only for a `tools/call` of a send tool, as `stdio` frames. Read through a 512 KiB + 1 cap; 15 s to read. | Exact and +1 byte for both bounds; a 65 KiB non-send call refused (413) before the SDK; slow body closed at 15 s. |
| Response | 8 MiB per message, checked before encoding (the stdio output preflight, in a wrapper between the session's guard and its SDK transport); write timeout 2 min 45 s. | A maximum-size reply delivered; an over-size reply closes only its session; a cancelled or dropped request leaves its session open; a send held for 2 min 14 s still replies; a reader whose receive buffer fills makes the reply write block: the guard ends that session at the tool deadline (10 s for reads, 2 min 15 s for a send) and the slot is freed when the write returns (at the write timeout, or at stop), without affecting another session. |
| Keep-alive | 60 s idle per connection. | Idle connection closed at 60 s. |
| Sessions | 8 open; a session closes after 10 one-minute sweeps without a request (9 to 10 min of running time; suspended time counts as at most one sweep; a request refused with 503 still counts as activity); the guard's per-session limits (one tool call, four active requests, 1,024 notifications) unchanged. At most 8 tool calls run at once across all sessions (one tool credit per session × 8 sessions). | 9th `initialize` gets 503 and no session; an idle session closes at 10 min and its ID answers 404; with 8 sessions each running a tool call, a further `tools/call` gets `busy` and succeeds once one ends. |
| In flight | 12 requests (messages with an ID) across all sessions; notifications and `DELETE` are neither counted nor refused. Below the connection limit, so that the refusal can be sent. Held tool calls reach at most 8 (one per session); 4 remain for short requests. | With the limit lowered to 8 and 8 calls held, the next request gets 503 before the SDK while a notification and a `DELETE` pass; the next request after one ends succeeds. The production value is below the connection limit. |
| Process-wide policies | Existing: one send at a time and the send/lookup rate limits, the store's admission, the download cache's single slot. Shared by all sessions. | Two sessions' concurrent sends: one runs, the other `busy`; the rate limit counts both sessions. |
| Refusal reporting | Per-reason counters for HTTP refusals (`host_origin`, `unauthenticated`, `not_found`, `method`, `body`, `session`, `capacity`); one summary line per reason at most once per 60 s; no client data in it. | 10,000 unauthenticated requests produce at most one summary line per minute and no diagnostics-queue failure. |
| Proxy | Each response body capped at 8 MiB + 64 KiB and each SSE event too (`MaxEventSize`): either bound alone leaves one reply type unbounded; 5 s to connect; 3 min per request; at most 8 requests written at once (a ninth gets `-32001`); its own `ping` every 4 min after `initialize` succeeded (1 min after a 503), outside the 8 write slots; at most 10 connections, 2 kept idle, closed after 30 s idle; no retries, no redirects, no proxy; stdio frame bounds as embedded `stdio`. | Over-size response (SSE and JSON), redirect, slow daemon, daemon stopped mid-call: stderr reason, exit 1, stdout protocol-only; a cancellation, a `ping` and a second call during a running call reach the daemon at once; a relay whose client is silent for 30 min keeps its session. |
| Token file | Read at most 128 bytes; exact format only. | 129-byte file and malformed contents refused with the remedy, unchanged. |
| Stop | HTTP step: at most 5 s (listener, sessions, handlers). Owner: 10 s from `BeginStop`, unchanged. Whole `serve` stop: 15 s (`serveShutdownTimeout`); past it, exit 1 and "shutdown timed out", cleanup not abandoned. | A stop with an idle daemon finishes in under 10 s with exit 0; a handler that ignores cancellation: the `http` step returns at 5 s, the owner still gets its full 10 s, exit 0 if both finish within 15 s. |

## Feasibility and Review Gates

Before implementation, commit `feasibility.md` marked **Verified**, with harness sources under
`specs/010-http-daemon-connect/testdata/feasibility/` (explicit `go test` commands in this module, not production
packages), recording the source commit, commands and the native OS/architecture of each run:

- **F1 Session router on the exported transport**: with `StreamableServerTransport` connected through
  `Server.Connect` (guard attached, `connection.server` and `toolLookup` left nil), the SDK `StreamableClientTransport`
  completes `initialize`, `notifications/initialized`, `tools/list`, a `tools/call`, a guard `busy` reply, a
  `notifications/cancelled` for a running call, and `DELETE`; a closed session answers 404. Record any behaviour that
  differs from the SDK handler. A wrapper between the guard and the SDK transport refuses an over-size reply with
  the stdio preflight and size check, and closes only that session. A call the client cancels, and a request it
  drops, leave the session open with its tool credit free: the wrapper discards the undeliverable reply.
- **F2 Admission before dispatch**: with a session's tool credit held, further calls get `busy` without starting a
  handler; with the in-flight and session limits reached, requests are refused before they reach the SDK (the
  router reads and checks the body before the session and in-flight checks; the connection limit bounds that
  memory, at most 128 × 512 KiB, which only a token holder can send; the probe ran with a limit of 16); an over-size body never reaches `readBatch`.
- **F3 Stop and quiet stop**: closing sessions while a tool runs cancels it, handlers return, the HTTP server stops
  within its wait, and the simulator's quiet-stop check still passes with the HTTP server running and after it stops
  (no counted goroutine left).
- **F4 Relay**: the proxy over the real router passes every message unchanged, refuses redirects and over-size
  responses, dials only loopback (a `localhost` mapped elsewhere is refused), sends `DELETE` on stdin EOF, and keeps
  stdout protocol-only when the daemon stops mid-call.
- **F5 SDK error latch**: list which authenticated client inputs reach the SDK server logger at error level through
  the HTTP transport, and show that unauthenticated or router-refused requests never do.

Run F1–F4 natively on Windows, Linux and macOS (local or approved CI runners); WSL2 and cross-builds are not native
evidence. If a gate fails, revise this design (for example, fall back to the SDK handler with a pre-dispatch HTTP
guard) rather than accept a gap; an SDK pin change is an owner decision. The owner-judge design PASS must cover the
committed feasibility evidence and tasks before `/speckit-implement`; the code PASS and native evidence precede the
pull request. Record unrun controls as not verified in `verification.md`.

## Abuse Cases (negative tests, synthetic data)

- Every method and path without, with a wrong, a malformed, a `Basic`-scheme, a duplicated or an old token: 401,
  no session, no tool, no store read (SC-002).
- `Origin` present (any value), `Host` of another name or port, DNS-rebinding style `Host`: 403 before the token check.
- Session ID guessed, reused after `DELETE`, after idle timeout, after restart: 404; a session ID without the token:
  401.
- Batch body, two messages, deep nesting, duplicate keys, a 65 KiB non-send call, a 513 KiB send call: refused before
  the SDK, nothing sent or written.
- A request before a successful `initialize`, after each refused `initialize` variant, and a `_meta` protocol
  version on each method, over `stdio` and HTTP: refused, the SDK error latch quiet, the process running.
- Send and download over HTTP and `--connect` with an empty `send_allowed_recipients` and with
  `media_download_enabled = false`: denied as over `stdio`, nothing sent, fetched or written; rate limits counted
  across sessions.
- `--listen 0.0.0.0:8000`, a LAN address, `[::]`, a host name, port 0: startup refused, no connection attempt.
- `--connect` with `https`, a LAN address, credentials in the URL, a query, a fragment, another path, a redirect from
  the daemon, a missing or unsafe token file: refused with a stderr reason, stdout empty, no lock or store opened.
- Token file as a link, with extra permissions, with a second hard link, truncated, over 128 bytes: refused unchanged
  with the remedy, natively per platform.

## Complexity Tracking

No constitutional deviations requested.
