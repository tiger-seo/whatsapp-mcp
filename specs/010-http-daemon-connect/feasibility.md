# Feature 010 Feasibility

**Status**: Draft

Gates F1–F5 of the [plan](plan.md#feasibility-and-review-gates). Nothing here is verified yet. This file records the
baseline (T001) and the probe plan; T002–T007 add their results below.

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
- **B3. `Server.guards` entries are never removed.** `Server.Connect` adds `s.guards[ss] = guard`
  (`server.go:140`) and nothing deletes it. For `stdio`, with one session per process, this is harmless. For
  `serve`, every session over the daemon's lifetime leaves an entry holding its guard and SDK session, so memory
  grows without bound. F1 must count entries after repeated open and close cycles. The fix (remove the entry when the
  session closes) is not in any task yet; T008 has to place it, for example in T019.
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
