# Feature 010 Verification: HTTP Daemon and Shared Session

Evidence for feature 010. Commands, dates, commits, counts and exit codes read from the commands themselves. A step
that was not run is "not verified".

## Owner reviews

| Stage | Date | Commit | Verdict | Owner decision |
| --- | --- | --- | --- | --- |
| design | 2026-12-17 | 961c989 | BLOCK | |
| design | 2026-12-17 | 2a26024 | BLOCK | |
| design | 2026-12-18 | 5d070d9 | BLOCK | |
| design | 2026-12-18 | f611d82 | CONCERNS | Accept decisions 2, 3, 5, 6 and 7; fix the low finding (2026-12-18) |
| design | 2026-12-18 | f0c3101 | CONCERNS | Fix finding 8, restate the revisit points, approve the budget values (2026-12-18) |
| design | 2026-12-18 | 6fbac4d | CONCERNS | Accept that a token holder can also fill the connection slots (2026-12-18) |
| design | 2026-12-18 | c76c950 | PASS | |

## Feasibility

Probes F1-F5 and their results are in [feasibility.md](feasibility.md). Summary on 2026-12-17:

| Gate | Windows (native) | WSL2 | Linux native (amd64) | macOS native (arm64) |
| --- | --- | --- | --- | --- |
| F1 router | pass | pass | pass | pass |
| F2 admission | pass | pass | pass | pass |
| F3 stop | pass | pass | pass | pass |
| F4 relay | pass | pass | pass | pass |
| F5 latch | pass | pass | pass | pass |

Linux and macOS: 2026-12-18, commit `ea46ac9`, CI run 50264580508 (temporary job approved by the owner, since removed), 7 of
7 commands exit 0 and 46 passing tests and subtests on each; commands in [feasibility.md](feasibility.md#t007-native-runs).

The full `ci` run of the same push (50264580387) failed in two places that this branch does not change: `govulncheck`
(Go 1.27.4 standard library, fixed in 1.27.5; also in run 49003735492 on 2026-12-12) and
`TestMCPStdioOfflineRead/info` on Linux ([backlog](../../docs/backlog/008-stdio-offline-read-busy.md)).

F5 result for the owner's decision at the design review: none of 47 single authenticated inputs on the HTTP path
fired the SDK error latch, but two other things do with today's guard: a `tools/list` or `tools/call` after an
`initialize` the guard refused (HTTP and `stdio`), and per-request protocol metadata on `ping`, `initialize` or
`logging/setLevel` (`stdio` only). Without the guard a duplicate `notifications/initialized` does too (positive
control). The design answers both with [research R9](research.md#r9-one-protocol-handshake-on-every-transport),
implemented on 2026-12-18 (T037, below). See [research R7](research.md#r7-residual-risks-to-record).

## Implementation: foundation (T036, T010, T009, T012, T037, T011)

2026-12-18, working tree on top of `a48855b` (not committed at the time of the runs), Windows 10 amd64, Go 1.27.4,
`CGO_ENABLED=0`, synthetic data only.

| Command | Result |
| --- | --- |
| `gofmt -l .` | no output |
| `go vet ./...`; `go vet ./internal/wa/testdata/cmd/session-check`; `go mod verify` | exit 0, 0, 0 |
| `go build ./cmd/whatsapp-mcp` for windows/amd64, linux/amd64, linux/arm64, darwin/amd64, darwin/arm64 | exit 0 each |
| `go vet` of the changed packages for linux/amd64 and darwin/arm64 | exit 0, 0 |
| `go test -count=1 ./cmd/whatsapp-mcp` | exit 0, 220 s |
| `go test -count=1 ./internal/mcp` | exit 0, 198 s |
| `go test -count=1` of `private`, `config`, `lock`, `mcp`, `media`, `store`, `token`, `wa` together | exit 1: `mcp` only, see below; the other seven pass |
| the five feasibility packages (command in [feasibility.md](feasibility.md#t007-native-runs)) | exit 0 |
| `git ls-files --eol` | no `w/crlf` |

In the combined run three large-data tests of `internal/mcp` (two cases of `TestMCPMessageAcceptanceScale` and
`TestMessageBudgetContextRows`) passed the 5 s store deadline while the `store`, `media` and `wa` tests ran beside
them. The package alone passes.

WSL2 (kernel 5.15.90.1, Go 1.27.4; not native Linux): `go test -count=1 -v -run
"Publish|Token|Create|Load|Replace|Link|Leftover|Mode|Permissions|FIFO|Listen|Connect" ./internal/private
./internal/token ./internal/config`: exit 0, 41 passing tests and subtests, none failed or skipped, the publish on
tmpfs (`/dev/shm`) included.

`go test ./...` was not run as one command; the packages left out import nothing that changed. `govulncheck` was not
run (it failed on this toolchain before this change, above).

Two things the tasks did not ask for:

- Until the relay exists (T027), every command refuses `--connect` and `WHATSAPP_MCP_CONNECT` with exit 2, so that
  `stdio` cannot start an embedded session when a relay was asked for.
- Existing guard tests got the `initialize` preamble, and the two tests that called `Subscribe` now expect
  `method not found`, as T037 says. No other assertion changed.

## Implementation: User Story 1 (T013-T022)

2026-12-18, working tree on top of `5701c1f` (not committed at the time of the runs), Windows 10 amd64, Go 1.27.4,
`CGO_ENABLED=0`, synthetic data and the simulated account only; no real account.

Before the implementation, `go test ./cmd/whatsapp-mcp -run '^TestServe' -count=1 -v -timeout 8m`: exit 1, 110 s.
Top level 5 failed and 1 skipped (Unix signals); subtests 6 passed, 10 failed, 1 skipped (Unix file mode). Each
failure was `serve is not listening` or `serve did not refuse within 5s`, against the owner-only `serve`. The HTTP
tests were not run against the placeholder router by this run.

| Command | Result |
| --- | --- |
| `gofmt -l .` | no output, exit 0 |
| `go vet ./...` | exit 0 |
| `go mod verify` | `all modules verified`, exit 0 |
| `go build ./cmd/whatsapp-mcp` | exit 0 |
| `go build -o /dev/null ./cmd/whatsapp-mcp` for windows/amd64, linux/amd64, linux/arm64, darwin/amd64, darwin/arm64 | exit 0 each |
| `go vet ./cmd/whatsapp-mcp ./internal/mcp` for linux/amd64 and darwin/arm64 | exit 0, 0 |
| `go vet`, `go test -count=1`, `go build -o /dev/null` of `./internal/wa/testdata/cmd/session-check` | exit 0, 0, 0 |
| `go test ./... -count=1 -timeout 30m` | exit 0: 12 packages `ok` with tests, `media/downloadapi` without tests to run, `media/sendapi` without test files; `cmd` 335 s, `mcp` 353 s, `store` 394 s, `wa` 177 s |
| `WA_MEASURE=1 go test ./cmd/whatsapp-mcp -run '^TestServeStop(WithACallInFlight\|WithAHandlerThatIgnoresCancellation\|WhileTheAccountHoldsASend)$' -count=1 -v -timeout 15m` | exit 0, 302 s: 50 consecutive stops of each of the three kinds and the one `stdio` reference passed, none failed or skipped |
| `go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...` | **exit 1**: GO-2026-7052, -7051, -7049 and -7038, all in the Go 1.27.4 standard library, fixed in 1.27.5 |
| `git ls-files --eol`, new files included | no `w/crlf` |
| WSL2 (kernel 5.15.90.1, linux/amd64, Go 1.27.4; not native Linux): `go test -p 1 ./internal/mcp ./cmd/whatsapp-mcp -count=1 -timeout 20m -v -run "HTTP\|^TestServe\|^TestProcess\|^TestShell\|^TestMCPStdioDeviceFault\|^TestMCPStoreFailureShutdown\|^TestDownloadNever\|^TestConnect\|^TestRefusalSummary"` | exit 0: 76 top-level tests and 112 subtests passed, none failed or skipped, the Unix signal and file mode cases of `serve` included; a stalled reader ends its session at 10 s here too |

`govulncheck` names traces through the new server. Those into `net/http`'s HTTP/2 code need HTTP/2, which a server
without TLS and without `Protocols` set does not speak. The `encoding/json` finding (GO-2026-7038) is in code that
reads and writes MCP messages; over HTTP it is behind the token. The toolchain was not changed.

### What the tests observed

- A client that stops reading a large reply: on Windows the reply write blocked and the guard ended that session at
  the 10 s tool deadline; another session was served. Cancelled and dropped requests keep their session.
- A burst of denials and tool errors against a slow stderr failed the diagnostics (`failed=true`), the known
  behaviour of `docs/backlog/008-rapid-send-diagnostic-overflow.md`; the `initialize`/`DELETE` loop did not.
- Stop with a held send: `serve` and embedded `stdio` both leave 0 chats and 0 messages (the outcome is unknown, so
  nothing is recorded). The send ends at once, because the stop signal also cancels the context the owner was
  started with, so the owner begins its own stop beside the `http` step. `stdio` does the same.
- The 5 s bound of the `http` step was exercised with a local read that ignores cancellation, not with a send.

### Judgement calls

- `serve` keeps plain-text `slog` logs and plain-text startup errors, as before this change; only the MCP server's
  records, the HTTP lines and terminal faults go through a bounded diagnostics instance. Research R6 says "the same
  diagnostics on stderr" as `stdio`. So a `serve` whose stderr blocks can block its ordinary logging, as it could
  before. The owner has not decided this.
- T016 asked for `internal/wasim`. `serve_test.go` uses the real owner with transports that refuse and count every
  dial instead; the owner accepted this on 2026-12-18. T022 uses `wasim`.
- Existing tests changed, because `serve` now listens and offers the tools:
  - a `--listen` address of its own for each `serve` start;
  - `serve` watches the tool store and the device fault like `stdio` (`TestMCPStoreFailureShutdown`,
    `TestMCPStdioDeviceFault`, both now expect exit 1);
  - `TestDownloadNotAvailableOutsideEmbeddedStdio` is now
    `TestDownloadNeverRunsFromStandardInputOfServeOrConnect` and no longer expects `serve` to prepare no downloads
    directory;
  - `TestProcessUnpairedShellsHaveNoTCPListener` is now `TestProcessUnpairedShellsOpenOnlyTheAskedListener`.
- Production code changed for a test: `newSDKLatch` in `cmd/whatsapp-mcp/toolwiring.go`.

## Owner decisions

Raised by the design reviews of 2026-12-17 and 2026-12-18. The owner (`tiger-seo`) decided on 2026-12-18; recorded in
`docs/specification.md` §8.11. The accepted items are residual risks with every application bound enforced; no expiry
date was set.

| # | Question | Decision |
| --- | --- | --- |
| 1 | Native Linux and macOS runs | Temporary CI job approved; done. |
| 2 | A burst of guard denials or tool errors from authenticated clients fills the 16-record diagnostics queue and stops the daemon for every session | Accepted; revisit before the next tagged release that includes `serve` ([backlog](../../docs/backlog/008-rapid-send-diagnostic-overflow.md)). |
| 3 | Another process on the port, port 8000 included, receives the token from `--connect` | Accepted; the operator guide says so. |
| 4 | n8n's `DELETE` on close, its request timeout, re-initialization after a `404`, and `Origin` from Electron clients | Not verified; needs real clients. |
| 5 | Embedded `stdio` stops offering the 2026-07-28 protocol (FR-017, R9); only the go-sdk client's fallback was checked | Accepted. |
| 6 | The other residual risks of [research R7](research.md#r7-residual-risks-to-record), among them a session whose `initialize` was refused over HTTP holding one of 8 slots until the idle close | Accepted. |
| 7 | A local process without the token takes all the connection slots (16 when accepted, 128 since row 8); new connections are closed and `--connect` relays exit | Accepted; the alternative is in the [backlog](../../docs/backlog/010-connection-exhaustion.md), to revisit before the next tagged release that includes `serve`. |
| 8 | Round 5: clients that hold the token can fill the 16 slots too (idle keep-alive connections of several `--connect` relays), and a relay then exits 1; decision 7 does not cover this | Fix: 128 connections, and at most 10 (2 idle) per relay. A direct HTTP client with the token is not held to that cap. |
| 9 | Round 6: a direct HTTP client with the token can fill all 128 connections, and a quiet relay then exits 1; decision 7 named only a process without the token | Accepted; revisit with decision 7. |

Round 5 also asked for a release as the revisit point of decisions 2 and 7 (`v0.2.0` already offers sending), done
above, and for an approval of the values: the owner approved the plan's budget table, with 128 connections, on
2026-12-18.

## Not verified

- F1-F5 on linux/arm64 and darwin/amd64.
- macOS: nothing after the design review has run there (only `go vet` and the builds for darwin from Windows).
- Native Linux: nothing after the design review. The WSL2 run below covers three packages only, not `internal/mcp`.
- The token publish on btrfs, XFS and ZFS, and on a file system without the no-replace rename (only the error mapping
  is tested).
- The relay (`stdio --connect`) and the `token` command do not exist yet.
- `serve` with a real client (n8n, a desktop assistant) or a real account.
- No race detector run: the gates use `CGO_ENABLED=0`.
