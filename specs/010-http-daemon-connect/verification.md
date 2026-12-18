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
- No HTTP listener, `serve` endpoint, relay or `token` command exists yet.
