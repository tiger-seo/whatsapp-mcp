# Feature 010 Feasibility

**Status**: Verified

Gates F1–F5 of the [plan](plan.md#feasibility-and-review-gates). The baseline (T001), the probe plan and the results of
T002–T006 on Windows and WSL2 are below, and the native Linux and macOS runs are in [T007](#t007-native-runs).

## Baseline and Probe Plan

2026-12-12, planning baseline `9053d19` on `010-http-daemon-connect`. Feature 009 is merged into the branch
(`git merge-base --is-ancestor b0c84f0 HEAD`, exit 0). Go reports `go1.27.4 windows/amd64`. `CGO_ENABLED=0 go mod
verify`: exit 0, "all modules verified".

### Pins

| Module | Pin in `go.mod` | `go.sum` |
| --- | --- | --- |
| Go | `go 1.27.0`, `toolchain go1.27.4` | |
| `github.com/modelcontextprotocol/go-sdk` | `v1.8.0` | module and `go.mod` hashes present |
| `go.mau.fi/whatsmeow` | replaced by `github.com/tiger-seo/whatsmeow v0.0.0-20261130225948-dc20f32f0d24` | module and `go.mod` hashes present |
| `modernc.org/sqlite` | `v1.62.0` | |
| `golang.org/x/sys` | `v0.50.0` | |

No probe may change a pin. An SDK or whatsmeow pin change is an owner decision.

### SDK symbols the plan relies on (go-sdk v1.8.0, `mcp/streamable.go`)

| Symbol | Line | What it means for the design |
| --- | --- | --- |
| `StreamableServerTransport` (exported `SessionID`, `Stateless`, `EventStore`) | 789 | Exists as planned. `jsonResponse`, `logger` and `shouldPropagateCancellation` are unexported, so a router outside the SDK gets SSE replies, the discard logger and no request-lifetime cancellation. |
| `(*StreamableServerTransport).Connect` | 840 | Creates the connection with a 10-message `incoming` channel and the standalone stream `""`. |
| `(*StreamableServerTransport).SupportsProtocolVersion` | 871 | 2026-07-28 only when `Stateless`; our sessions are stateful. |
| `(*StreamableServerTransport).ServeHTTP` | 1203 | Handles **only `GET` and `POST`**; any other method gets `405` with `Allow: GET, POST`. See B1. |
| `streamableServerConn.server`, `.toolLookup` | 893–894 | Set only by `connectStreamable` (527–535). With both nil: the standard method table (1475–1478), the SDK's default protocol list in one rejection message (1535–1537), and `validateMcpHeaders` with a nil lookup (1618). As research R1 expected. |
| `servePOST` body read | 1422 | `io.ReadAll(req.Body)` with no cap of its own; the cap comes from the handler's `MaxBytesReader` (337), which our router replaces. |
| `readBatch` | 1439 | Batch handling depends on the protocol version taken from the request context (1445–1450). See B2. |
| `StreamableClientTransport` (`Endpoint`, `HTTPClient`, `MaxRetries`, `DisableStandaloneSSE`, `MaxEventSize`) | 1966 | Exists as planned. `MaxEventSize` (default 16 MiB, `event.go:70`) bounds one SSE event. See B4. |
| `closeDeleteTimeout` | 2023 | The client's `DELETE` on close is bounded at 5 s. |

Research R1 cites `connectStreamable` at "lines 527–538 and 686". In v1.8.0 the function is at 527–535 and the handler
calls it at 434, 675 and 703. The meaning is unchanged.

### `internal/mcp` symbols

`Server.Connect` (`internal/mcp/server.go:132`) wraps any `sdk.Transport` in `guardedTransport` and calls the SDK
server's `Connect` directly, not `connectStreamable`. A watcher per session closes its guard when the SDK error latch
or the diagnostics failure fires. `validateFrame` (`transport.go:287`), `framedConnection.Write` (394),
`fitsOutputFrame` (510) and `preflightFrame` (515) exist as tasks T018, T019 and T026 assume.

### CI targets

`.github/workflows/ci.yml`: one build job for `windows/amd64`, `linux/amd64`, `linux/arm64`, `darwin/amd64` and
`darwin/arm64`, and a test matrix on `ubuntu-latest`, `windows-latest` and `macos-latest`. Its `./...` sweep skips
`testdata`, so the probes below do not run in CI unless a temporary job is added with owner approval (T007).

### Baseline findings for the probes

These came from reading the source. No probe has run. Each is a check the named probe must make.

- **B1. `DELETE` is not handled by the exported transport.** The SDK handler implements `DELETE` itself
  (dispatched at 546, `serveStatefulDELETE` at 601), so the plan's router must do the same: look up the session, close it through
  `ServerSession.Close` (which cancels running calls), remove its ID and answer `204`. F1 must show this, and that the
  SDK client's `DELETE` on close gets `204`, not the transport's `405`.
- **B2. The protocol version reaches the transport only through an unexported context key.** The handler validates
  the `MCP-Protocol-Version` header and stores it under `protocolVersionContextKey{}` (347–358); our router cannot
  set that key. The transport then sees an empty version and treats the request as 2025-03-26 (1445–1448). So the
  router must validate the header itself: an absent value or one of the stateful versions the server supports
  passes, and anything else gets `400`. F1 must record what an `initialize` asking for 2026-07-28 gets on this path.
  The endpoint contract says "refused by the transport with its standard error"; that holds only if F1 shows it.
- **B3. Corrected by F1: guard entries are released.** The first reading was wrong. `Server.Connect` adds
  `s.guards[ss]` and `ServerSession.Wait` (`internal/mcp/server.go`) deletes it. No entry leaks if the router calls
  `Wait` for every ended session, including one its guard closed. F1 counted 0 entries after 20 sessions. That call
  is a requirement on T019, not a new fix.
- **B4. The client already has an SSE event cap.** `StreamableClientTransport.MaxEventSize` can carry the proxy's
  8 MiB + 64 KiB response bound instead of, or as well as, a body wrapper. F4 must show which one stops an over-size
  reply, and that the stdio side still refuses an output frame over 8 MiB.
- **B5. One failure closes every session.** The per-session watcher closes the guard on the process-wide SDK error
  latch and diagnostics failure. Over HTTP that ends all sessions at once, as research R7 records. F5 adds which
  authenticated inputs reach the latch.

### Probe plan

Packages live under `specs/010-http-daemon-connect/testdata/feasibility/`. They use synthetic data, `httptest` or
real loopback listeners, temporary private directories and `internal/wasim` only.

| Gate | Package | Task | Must show |
| --- | --- | --- | --- |
| F1 | `router` | T002 | `initialize`, `notifications/initialized`, `tools/list`, `tools/call`, a guard `busy`, `notifications/cancelled`, and `DELETE` through `Server.Connect` and the SDK client; a closed ID answers `404`; B1, B2 and B3; the response-size wrapper closes only its own session. |
| F2 | `admission` | T003 | A held tool credit gives `busy` without a handler; with the session and in-flight limits reached, requests are refused before the SDK; an over-size body never reaches `readBatch`. |
| F3 | `stop` | T004 | Closing sessions cancels a running tool, handlers return within 5 s, and the quiet-stop check passes with the HTTP server running and after it stops; stop order unchanged. |
| F4 | `relay` | T005 | Messages unchanged both ways; redirects and over-size replies refused (B4); a `localhost` mapped to a non-loopback peer refused; `DELETE` on stdin EOF; stdout protocol-only when the daemon stops mid-call. |
| F5 | `latch` | T006 | Which authenticated inputs reach the SDK server logger at error level (B5); no unauthenticated or router-refused request does. |

Commands, run natively on Windows, Linux and macOS with `CGO_ENABLED=0` (T007):

```sh
go test -count=1 ./specs/010-http-daemon-connect/testdata/feasibility/router ./specs/010-http-daemon-connect/testdata/feasibility/admission ./specs/010-http-daemon-connect/testdata/feasibility/stop ./specs/010-http-daemon-connect/testdata/feasibility/relay ./specs/010-http-daemon-connect/testdata/feasibility/latch
go vet ./specs/010-http-daemon-connect/testdata/feasibility/router ./specs/010-http-daemon-connect/testdata/feasibility/admission ./specs/010-http-daemon-connect/testdata/feasibility/stop ./specs/010-http-daemon-connect/testdata/feasibility/relay ./specs/010-http-daemon-connect/testdata/feasibility/latch
```

Record for every run: source commit, exact command, date, OS/architecture, counts and the exit code read from the
command itself. WSL2 and cross-builds are not native evidence. `**Status**: Verified` only when every gate passes or
is listed as an owner-accepted limit or as the control of a named task.

## F1 Session Router: FAILED

2026-12-12, source `6eb7b49` plus the uncommitted harness `testdata/feasibility/router/router_test.go`,
windows/amd64, go1.27.4, `CGO_ENABLED=0`. Linux and macOS: not run.

| Command (package `./specs/010-http-daemon-connect/testdata/feasibility/router`) | Exit | Result |
| --- | --- | --- |
| `go vet <package>` | 0 | |
| `go test -count=1 -v <package>` | 1 | 9 tests: 7 pass, 2 fail (`TestCancelKeepsSession`, both cases; `TestDisconnectKeepsSession`) |
| `go test -count=20 -v -run 'TestCancelKeepsSession\|TestDisconnectKeepsSession\|TestCancelNotificationAlone' <package>` | 1 | cancel 20/20 fail in both cases, disconnect 20/20 fail, notification alone 20/20 pass |

### The failure

A client that cancels a call, or drops its POST, loses its whole session. The SDK transport cannot deliver the reply
(`rejected by transport: undelivered message: stream not connected or already closed`), and
`guardedConnection.Write` treats every write error as fatal and closes the session. Over `stdio` the reply goes to
the pipe and the session continues. The SDK client cancels this way by default: it closes the POST and sends
`notifications/cancelled`. A handler that returns promptly fails the same way as a slow one. Only the notification
with the POST left open keeps the session.

### Passed

- SDK client with default options: `server/discover` (400 from the router's version check), fallback `initialize`
  (negotiates 2025-11-25), `GET` 405, `notifications/initialized`, `tools/list` (5 read tools), `tools/call`,
  `DELETE` 204; the closed ID then answers 404.
- A second call while the credit is held returns the `busy` tool result; one backend call.
- `DELETE` during a running call cancels it and returns 204; the caller gets `request terminated without response`.
- A reply over the wrapper's limit closes only its session (404 afterwards); the other session still works.
- 0 guard entries after 20 sessions, half closed by the client and half by the guard.
- The SDK error latch did not fire in any test that passed.

### Differences from the SDK handler, and protocol versions

| Request without a session | With the router's version check | Without it |
| --- | --- | --- |
| `initialize` asking 2026-07-28, no header | 200, negotiated 2025-11-25 | same |
| `initialize` asking 2026-07-28, header | 400 plain text (router) | 400 JSON-RPC `-32020`, missing `Mcp-Method` |
| `initialize` asking 2025-06-18 | 200, 2025-06-18 | same |
| `initialize`, header `1999-01-01` | 400 (router) | **200, accepted** |
| `server/discover` | 400 (router) | 400 (no session) |

So the router needs its own `MCP-Protocol-Version` check, and the endpoint contract's "refused by the transport with
its standard error" is not what happens. `DELETE` is the router's own (B1). The SDK client logs nothing fatal on the
400 to `server/discover`.

### Limits

- Read tools and a synthetic backend only; no send or download.
- The over-size test lowers the wrapper's limit to 64 bytes. The harness copies only the size rule: the production
  preflight is unexported, and the 8 MiB boundary is not measured here.
- The router is a stub: no Host, Origin, token or slot checks (F2 covers limits).

### Design revision (approved by the owner 2026-12-12, rerun below)

The T018 wrapper between the guard and the SDK transport drops a reply the transport cannot deliver: after the size
check passes, an error from the inner `Write` is reported to the guard as success. The guard then releases the
request's credit and keeps the session. An over-size or unencodable reply still returns an error and closes the
session. `guardedConnection` and `stdio` stay unchanged. Consequences to accept: a reply lost this way, including a
send result, is not redelivered; a reader stalled past the write timeout loses its connection and keeps its session,
as T014 already expects. The SDK's error values are in an internal package, so the wrapper cannot single out the
undelivered case; its other causes are a session that is already closing.

Open for F4: an SDK client behind `stdio --connect` also sends `server/discover` first. The router's 400 is an HTTP
failure, which the plan says ends the relay. Not probed yet.

## F1 Rerun with the Revised Wrapper: Passed on Windows

2026-12-12, source `6eb7b49` plus the uncommitted harness and design edits
([research R8](research.md#r8-replies-that-cannot-be-delivered)), windows/amd64, go1.27.4, `CGO_ENABLED=0`. The
harness changed: the wrapper discards an undeliverable reply, the router checks the version header on `POST` only and
after the method, and the cancel and disconnect cases also require that no request stream is left. Linux and macOS:
not run (T007).

| Command (package as above) | Exit | Result |
| --- | --- | --- |
| `go vet <package>` | 0 | |
| `go test -count=1 -v <package>` | 0 | 9 of 9 tests pass |
| `go test -count=20 <package>` | 0 | pass |

A cancelled call and a dropped POST now leave the session open: the next call succeeds, the session holds only its
standalone stream, and no request stays registered. The over-size reply still closes only its session.

Not shown: a reader that stalls until the write timeout (T014), and a send whose reply is discarded (no send tool in
the probe). The other limits of the first run still apply.

## Probes F2 to F5: Passed on Windows and WSL2

Source `88d3879` for the first run; the relay and latch probes were extended after the design review (see the findings below and the rerun) (the probes are committed there; the shared harness is `testdata/feasibility/harness`, a scratch copy
of the F1 router with the endpoint contract's checks, the 16-connection accept limit and a bounded `Stop`).
2026-12-17, go1.27.4, `CGO_ENABLED=0`, every exit code read from the command itself.

| Gate | Package | What the probe shows | Windows result |
| --- | --- | --- | --- |
| F2 | `admission` | Held credit gives `busy` and starts no handler (5 calls, 1 handler). 8 sessions hold a call each: a 9th `initialize` gets `503`, `Retry-After: 5` and no session, further calls get `busy` from the guard, a call succeeds once one ends. With the in-flight limit lowered to 8 and 8 held, a request gets `503`, `Retry-After: 1` and does not reach the SDK; the next one succeeds. Bodies: exactly 64 KiB and exactly 512 KiB (send tool) pass, +1 byte, 65 KiB, 513 KiB, 1 MiB and 8 MiB get `413`, batches, two messages, bad JSON and an empty body get `400`; none reaches the SDK, and a valid request in the same session right after each succeeds. 17th connection is closed at accept without being read; a freed slot works. | 7 tests pass |
| F3 | `stop` | The real owner pairs a simulated account and is connected. HTTP step first (2 sessions with a held call each): the calls are cancelled, the HTTP step takes 1 ms, then the owner stops in about 0.1 s, the quiet-stop check passes, the marker is clean and no goroutine of the router or the SDK server transport is left (5 rounds). The owner's stop with the HTTP server and its sessions still running also passes. A handler that ignores cancellation: the HTTP step returns at its 5 s wait (clean = false), the owner still stops in 0.1 s with a pass and a clean marker, and the late handler ends when released. | 3 tests pass (7.7 s) |
| F4 | `relay` | A relay of newline-delimited JSON-RPC to `StreamableClientTransport` (`MaxRetries: -1`, `DisableStandaloneSSE`, no proxy, loopback peer check on the connected address, token on every request, redirects refused) passes `initialize`, `tools/list` and `tools/call` unchanged (result equal to the SDK client's direct result) and sends `DELETE` on stdin EOF (the session closes, the relay returns nil). A redirect is refused and its target is never hit. A `localhost` that connects to `192.0.2.7` is refused before a single byte is sent. A real SDK client over the relay (stdio side) connects, lists, calls and closes. Wrong token, unreachable daemon and a daemon stopped mid-call give a reason, an empty or protocol-only stdout and no token in the reason. | 8 tests pass |
| F5 | `latch` | 35 authenticated inputs on an initialized session, 5 before `notifications/initialized`, 7 bad `initialize` requests: none fires the SDK error latch (a valid lifecycle and the unknown methods, bad parameters, bad ids, duplicate `notifications/initialized`, unknown cancels, stray responses, deep nesting, a mismatching `Mcp-Method` header, six concurrent requests, double `DELETE`). 20 router-refused or unauthenticated requests (no, wrong and `Basic` token, foreign `Host`, `Origin`, bad method, headers, body, session) reach the SDK 0 times and never fire it. Sequences and per-request metadata do fire it: findings 6 and 9. Positive control: without the guard, a duplicate `notifications/initialized` sent to the SDK transport fires it, so the probe can see a firing. | 5 tests pass |

| Command | Exit | Result |
| --- | --- | --- |
| `go vet` of the five packages and the harness | 0 | |
| `go test -count=1` of the five packages | 0 | all `ok` (router 1.6 s, admission 0.7 s, stop 7.7 s, relay 1.1 s, latch 13.0 s) |
| `go test -count=20` router, `-count=20` admission, `-count=10` relay, `-count=5` stop, `-count=2` latch | 0 each | pass |
| WSL2 (Ubuntu, Linux 5.15 microsoft-nbd-WSL2, amd64, go1.27.4): `go vet` of the packages, then `go test -count=1 -p 1` of the five packages | 0 and 0 | all `ok`. Recorded as **WSL2, not native Linux**. |
| 2026-12-18, source `75b1278`, Windows: `go vet` of the five packages and the harness; `go test -count=1` of the five packages; `go test -count=2` latch and relay | 0, 0, 0 | all `ok` |
| 2026-12-18, source `75b1278`, WSL2: `go vet`, then `go test -count=1 -p 1` of the five packages | 0, 0 | all `ok` |

### Findings that change the design

1. **`http.Server.Shutdown` can use the whole 5 s HTTP wait.** It treats a connection that never sent a request
   (state `New`) as active until 5 s have passed, and the SDK client sometimes holds one. In F2 an ordinary cleanup
   took 5.04 s in 2 of 3 runs. The stop step must close the listener, close every session, wait for the handlers
   (at most 5 s), then call `Close`; it must not rely on `Shutdown` alone. T020 and the plan say so now. The F3
   numbers above use that order.
2. **A body far over the cap is not read to the end.** The router reads at most 512 KiB + 1 byte and answers `413`;
   a client that keeps uploading may see a reset of its connection instead of the status (64 MiB: reset; 1 MiB and
   8 MiB: `413`). Nothing reaches the SDK either way. The endpoint contract says so now.
3. **The in-flight limit is reached only by held calls plus other transient requests.** The guard allows one
   tool call per session, so at most 8 requests stay in flight for long (8 sessions); the others finish at once.
   The limit still protects against a burst. The probe lowered it to 8 to reach it deterministically. T014 uses the
   production value with the stalled-reader case and does the same lowering only for the deterministic case.
   Corrected 2026-12-18: the planned value of 16 equalled the connection limit, so over HTTP/1.1 it could never be
   reached. The design now says 12, counting requests only. The harness keeps 16, and neither the exemption of
   notifications and `DELETE` nor the relay's keepalive is probed; T014 and T023 test them.
4. **A bad `initialize` still creates a session.** With parameters that are an array, a numeric `protocolVersion`, an
   unsupported or 2026-07-28 version, or no `clientInfo`, the SDK answers `200` with a session ID and the session
   stays open until the 10 minute idle close. A token holder can use up the 8 slots with them. A missing `params`
   or `initialize` as a notification is refused with `400`. Accepted as the token-holder residual risk of
   [research R7](research.md#r7-residual-risks-to-record): the idle close reclaims the slots.
5. **The relay needs three rules the plan did not state.** (a) Both response bounds: the body cap stops an
   over-size JSON reply but, for an SSE reply, ends in a synthetic error response rather than ending the relay;
   `MaxEventSize` (8 MiB + 64 KiB) alone stops an SSE reply but not a JSON reply; with both, the relay ends with a
   reason in every case and nothing over the bound reaches stdout. (b) The SDK client answers a request whose stream
   ended without a reply (daemon stopped, stream cut) with a locally made error response; the relay must pass it on
   and then end with exit 1, otherwise it only ends at the next request or at stdin EOF. The daemon's own errors
   are wire errors, so the two are told apart by type, not by code or text. (c) A stdio client that opens with
   `server/discover` ends the relay unless the relay answers that one method itself with `-32601` and does not send
   it on; with that, the SDK client falls back to `initialize` and the whole conversation works. T005's "must not
   end on it" is met this way; T026 implements it.
6. **A sequence fires the SDK error latch; single inputs do not** (design review round 1, 2026-12-17). None of 47
   single authenticated inputs fires it, because the guard answers every duplicate, out-of-order or malformed message
   itself. But an `initialize` that the guard rejects itself (no `clientInfo`, array `params`, numeric
   `protocolVersion`) still gets a session ID from the SDK transport, and the next `tools/list` or `tools/call` in
   that session reaches the SDK before any `initialize` and fires the latch ("method invalid during
   initialization"): `TestInitializeVariantsThenRequests` shows 6 of the 20 failed-initialize rows fire it, and
   none of the valid-initialize rows; `ping` and notifications do not; an unsupported `protocolVersion` does not.
   That ends every session and stops `serve`. The same path exists over `stdio`. The design now has a guard rule
   ([research R9](research.md#r9-one-protocol-handshake-on-every-transport), T037). The committed probe runs the
   production guard without the rule, so it stays the evidence of the defect; T037's tests show the fix.
7. **The relay must read stdin while a call runs** (design review round 1). The SDK client's `Write` blocks until the
   reply headers arrive, which for a tool call is the reply. A relay that wrote one message at a time held back a
   `notifications/cancelled`, a `ping`, a second call and stdin EOF until the call ended. The probe relay now writes
   each request on its own goroutine (at most eight) and notifications in order; four new tests show a cancellation
   reaching the daemon during a held call, a second call getting `busy`, a `ping` answered, stdin EOF during a call
   sending `DELETE` in about 1 ms, and a `503` from the in-flight limit coming back as a `-32001` error without ending
   the relay (the SDK wraps the transport's error with `%w`, so `errors.Is` finds it).
8. **Stalled reader**: not probed as written. On Windows a 2.6 MB reply to a 4 KiB receive buffer never blocked the
   write (design review). The plan's expected outcome is restated (the guard ends that session at the tool deadline;
   the slot is freed when the write returns) and T014 records the result per platform.
9. **Per-request metadata fires the latch over `stdio`** (design review round 2, 2026-12-18, source `75b1278`,
   Windows and WSL2). A request whose `_meta` names the 2026-07-28 protocol skips the SDK's lifecycle. Over the
   guarded transport that `stdio` uses (`TestPerRequestMetaOverGuardedTransport`), as the first message: `ping`,
   `initialize` and `logging/setLevel` fire the latch; `tools/list` returns the tool list with no `initialize`;
   `server/discover` returns a result that offers 2026-07-28, which is what a current go-sdk client gets today.
   Over HTTP (`TestPerRequestMetaOverHTTP`) all ten inputs get `400` before the guard and none fires. The design
   rule is [research R9](research.md#r9-one-protocol-handshake-on-every-transport). Its prototype in a scratch
   worktree (not committed) answered the five guarded-transport inputs `-32602` or, for `server/discover`,
   `-32601`, and no failed-initialize row fired. `go test ./internal/mcp ./cmd/whatsapp-mcp` on the prototype
   showed which existing tests T037 changes; with them adapted by a test shortcut, four tests that send their own
   `initialize` failed on the shortcut itself (they passed without it), so this is not a full passing run.
   The relay's answers before a session, its ninth-request answer and its in-order `initialize` are not probed;
   the probe relay blocks at a ninth request. T023 tests them.

### Limits

- The probes are scratch code. The production body check (`validateFrame`: duplicate keys, nesting, ID rules), the
  stdio framing of the relay (`framedTransport`) and the production size preflight are unexported and are not
  exercised here; F1's wrapper copies only the size rule. T013, T018 and T023 test them.
- Timeouts (5 s headers, 15 s body, 60 s keep-alive, 2 min 45 s write, 10 min idle, 3 min proxy request; the write
  timeout and the proxy request timeout changed from 2 min 30 s and 2 min 45 s after the design review),
  431 on large headers and the stalled-reader case are not probed here; T014 and T023 cover them with a fake clock.
- F3 uses a synthetic held tool, not a store read, and no send. The owner and the simulator are the real ones.
- Linux and macOS: see T007.

## T007 Native Runs

2026-12-18, source `ea46ac9` (the probes as at `75b1278`), `CGO_ENABLED=0`, go1.27.4. The owner approved a temporary
CI job on the branch the same day; it was removed after the runs. GitHub Actions run
[50264580508](https://github.com/tiger-seo/whatsapp-mcp/actions/runs/50264580508), both jobs successful.

| Platform | Runner | Commands, each with its own exit code | Result |
| --- | --- | --- | --- |
| Windows 10, windows/amd64 | local | the runs recorded above | all `ok` |
| Linux, linux/amd64 (kernel 7.0.0-1024-azure) | `ubuntu-latest` (ubuntu-26.04 image) | `go vet` of the five packages and the harness; `go test -count=1 -p 1 -v` of the five; `-count=20` router, `-count=20` admission, `-count=10` relay, `-count=5` stop, `-count=2` latch | 7 of 7 exit 0; 46 passing tests and subtests (router 11, admission 7, stop 8, relay 12, latch 8), 0 failed, 0 skipped |
| macOS 26, darwin/arm64 (Darwin 25) | `macos-latest` | the same | 7 of 7 exit 0; 46 passing, 0 failed, 0 skipped |

The F5 tables of the Linux and macOS runs are identical line for line and show the rows of findings 6 and 9.

Every gate passes on the three platforms. What the probes do not show is the control of a named task:

| Not shown by the probes | Task |
| --- | --- |
| Host, Origin and token checks, the production body check, stdio framing of the relay, the 8 MiB preflight | T013, T018, T023 |
| Send and download over HTTP; the response bound at 8 MiB | T014, T015, T018 |
| Timeouts, `431`, a stalled reader (recorded per platform), a discarded send reply | T014, T018, T023 |
| A stop during a store read or a send | T022 |
| The guard rule of research R9 | T037 |
| The relay's local answers, keepalive and ninth request | T023 |
| Idle sweeps; the in-flight limit of 12 and its exemption | T014 |

Not run natively: linux/arm64 and darwin/amd64.
